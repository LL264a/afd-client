package engine

// v320_test.go — v0.32.0 回归: fetchRange 边拉边写流式改造。
//
//  1. 流式单元: fetchRange 经写入器逐块交付, 整段/短读/200 超长钳制。
//  2. 部分进度保留: 传输中断时已写盘字节切成完成前段 (旧版整段缓冲,
//     chunkTimeout/短读丢掉全部 16MB 部分进度 —— 遗留清单 #1/#12)。
//  3. 暂停保部分进度: 大段传一半按暂停, 已拉字节不重拉 (IDM 同款)。
//  4. 移除中止: 落盘中途 RemoveEx → errTaskRemoved, 不复活已删文件。
//  5. doneBytes 写入期推进: 速度采样在段传输中不再显示 0。

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// countingWriter: 计数写入器 (fetchRange delivered 断言用)。
type countingWriter struct {
	buf bytes.Buffer
}

func (cw *countingWriter) Write(p []byte) (int, error) { return cw.buf.Write(p) }

// TestV320_FetchRangeStreams: 全段送达 —— delivered == want, 内容逐字节一致。
func TestV320_FetchRangeStreams(t *testing.T) {
	payload := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-35/36")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload)
	}))
	defer hs.Close()

	cl := NewClient()
	cw := &countingWriter{}
	n, _, err := cl.fetchRange(context.Background(), Source{URL: hs.URL}, 0, 35, "", nil, 36, cw)
	if err != nil {
		t.Fatalf("fetchRange: %v", err)
	}
	if n != 36 {
		t.Fatalf("delivered = %d, 期望 36", n)
	}
	if !bytes.Equal(cw.buf.Bytes(), payload) {
		t.Fatal("流式交付内容与源不一致")
	}
}

// TestV320_FetchRangeShortReadKeepsPartial: 服务器干净 EOF 但少给字节 →
// errShortRead 且 delivered 保留已收字节 (旧版返回 nil 全丢)。
func TestV320_FetchRangeShortReadKeepsPartial(t *testing.T) {
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-99/100")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(bytes.Repeat([]byte{0xAB}, 40)) // 只要 40/100
	}))
	defer hs.Close()

	cl := NewClient()
	cw := &countingWriter{}
	n, _, err := cl.fetchRange(context.Background(), Source{URL: hs.URL}, 0, 99, "", nil, 100, cw)
	if !errors.Is(err, errShortRead) {
		t.Fatalf("错误 = %v, 期望 errShortRead", err)
	}
	if n != 40 {
		t.Fatalf("delivered = %d, 期望保留 40 (部分进度)", n)
	}
	if cw.buf.Len() != 40 {
		t.Fatalf("写入器收到 %d 字节, 期望 40", cw.buf.Len())
	}
}

// TestV320_FetchRange200Clamped: B2 怪癖 (start==0 回 200 整份) —— body 比
// 段长, 流式循环必须钳制到 want, 不把文件开头写进段外 (旧版 buf 尺寸天然
// 截断, 流式后靠显式钳制)。
func TestV320_FetchRange200Clamped(t *testing.T) {
	full := bytes.Repeat([]byte{0xCD}, 1000)
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK) // 忽略 Range, 回整份
		_, _ = w.Write(full)
	}))
	defer hs.Close()

	cl := NewClient()
	cw := &countingWriter{}
	n, _, err := cl.fetchRange(context.Background(), Source{URL: hs.URL}, 0, 99, "", nil, 1000, cw)
	if err != nil {
		t.Fatalf("fetchRange: %v", err)
	}
	if n != 100 {
		t.Fatalf("delivered = %d, 期望钳制到段长 100 (不是整份 1000)", n)
	}
	if cw.buf.Len() != 100 {
		t.Fatalf("写入器收到 %d 字节, 期望 100", cw.buf.Len())
	}
}

// TestV320_SplitProgressPrefix: 部分进度结算 —— 段切成完成前段 + 待续尾段。
func TestV320_SplitProgressPrefix(t *testing.T) {
	tk := &task{chunks: []chunk{{start: 1000, end: 1999}}}
	tail := tk.splitProgressPrefix(0, tk.chunks[0], 300, "SZ")
	if tail < 0 {
		t.Fatal("有尾段时应返回尾段下标")
	}
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if len(tk.chunks) != 2 {
		t.Fatalf("段数 = %d, 期望 2", len(tk.chunks))
	}
	pre, suf := tk.chunks[0], tk.chunks[1]
	if !pre.done || pre.start != 1000 || pre.end != 1299 || pre.by != "SZ" {
		t.Fatalf("前段 = %+v, 期望 [1000,1299] done", pre)
	}
	if suf.done || suf.start != 1300 || suf.end != 1999 {
		t.Fatalf("尾段 = %+v, 期望 [1300,1999] 待续", suf)
	}
	// 全段交付 (无尾段)
	tk2 := &task{chunks: []chunk{{start: 0, end: 99}}}
	if tail2 := tk2.splitProgressPrefix(0, tk2.chunks[0], 100, "X"); tail2 != -1 {
		t.Fatalf("全段交付应返回 -1, got %d", tail2)
	}
}

// firstShortThenHoldServer: 首个**整段抓取**请求只给 half 字节就断开,
// 之后的抓取请求挂在 gate 上等放行 —— 给测试留出检查"前缀已落盘"的窗口。
// 探测请求 (HEAD / bytes=0-0) 正常应答, 不消耗名额。
type firstShortThenHoldServer struct {
	payload []byte
	half    int
	gate    chan struct{}
	reqs    atomic.Int64
}

func (s *firstShortThenHoldServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	total := int64(len(s.payload))
	start, end := int64(0), total-1
	if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
		parts := strings.SplitN(strings.TrimPrefix(rng, "bytes="), "-", 2)
		if v, err := strconv.ParseInt(parts[0], 10, 64); err == nil {
			start = v
		}
		if len(parts) == 2 && parts[1] != "" {
			if v, err := strconv.ParseInt(parts[1], 10, 64); err == nil {
				end = v
			}
		}
		if end >= total {
			end = total - 1
		}
	}
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.Itoa(len(s.payload)))
		return
	}
	if start == 0 && end == total-1 {
		// 整段抓取请求: 第一个只给 half 字节就断开 (短读), 后续挂 gate
		if s.reqs.Add(1) == 1 {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", total-1, total))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(s.payload[:s.half])
			return
		}
		<-s.gate
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(s.payload[start : end+1])
}

// TestV320_PartialProgressBecomesDonePrefix: 传输中断 → 已写盘字节切成
// 完成前段并持久化 (旧版 chunkTimeout/短读丢掉全部部分进度)。
func TestV320_PartialProgressBecomesDonePrefix(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 4<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	hs := &firstShortThenHoldServer{payload: payload, half: 1 << 20, gate: make(chan struct{})}
	srv := httptest.NewServer(hs)
	defer srv.Close()
	var once sync.Once
	release := func() { once.Do(func() { close(hs.gate) }) }
	defer release() // 兜底放行, 防 Close 永等

	outDir := tmpDir(t)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetChunkMB(4); err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(srv.URL+"/partial.bin", outDir, 2)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	// 等首个短读发生 (前缀已切分落盘)
	statePath := filepath.Join(outDir, "partial.bin"+stateSuffix)
	deadline := time.Now().Add(20 * time.Second)
	var st engineState
	for time.Now().Before(deadline) {
		if b, rerr := os.ReadFile(statePath); rerr == nil {
			_ = json.Unmarshal(b, &st)
			found := false
			for _, ch := range st.Chunks {
				if ch.Done && ch.Start == 0 && ch.End == int64(hs.half)-1 {
					found = true
				}
			}
			if found {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	prefOK := false
	for _, ch := range st.Chunks {
		if ch.Done && ch.Start == 0 && ch.End == int64(hs.half)-1 {
			prefOK = true
		}
	}
	if !prefOK {
		t.Fatalf("状态文件应含完成前段 [0,%d] (部分进度保留), got %+v",
			hs.half-1, st.Chunks)
	}
	// 尾段存在且未完成 (首次传输中断会把尾段拆小, 起点不变)
	tailOK := false
	for _, ch := range st.Chunks {
		if !ch.Done && ch.Start == int64(hs.half) {
			tailOK = true
		}
	}
	if !tailOK {
		t.Fatalf("状态文件应含自 %d 起的待续尾段, got %+v", hs.half, st.Chunks)
	}
	// 放行 → 任务完成 → 文件逐字节一致
	release()
	tv := waitTask(t, m, id, 30*time.Second)
	if tv.Status != "done" {
		t.Fatalf("状态 = %q, 期望 done (err=%v)", tv.Status, tv.Error)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "partial.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("文件内容不一致: got %d 字节, 期望 %d (部分进度重拉会破坏内容)", len(got), len(payload))
	}
}

// trickleServer: 按 step 字节/间隔滴灌 (大段传一半按暂停的场景)。
type trickleServer struct {
	payload []byte
	step    int
	delay   time.Duration
}

func (s *trickleServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	total := int64(len(s.payload))
	start, end := int64(0), total-1
	if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
		parts := strings.SplitN(strings.TrimPrefix(rng, "bytes="), "-", 2)
		if v, err := strconv.ParseInt(parts[0], 10, 64); err == nil {
			start = v
		}
		if len(parts) == 2 && parts[1] != "" {
			if v, err := strconv.ParseInt(parts[1], 10, 64); err == nil {
				end = v
			}
		}
	}
	if end >= total {
		end = total - 1
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
	w.WriteHeader(http.StatusPartialContent)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	for off := start; off <= end; off += int64(s.step) {
		stop := off + int64(s.step)
		if stop > end+1 {
			stop = end + 1
		}
		if _, err := w.Write(s.payload[off:stop]); err != nil {
			return
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(s.delay)
	}
}

// TestV320_PauseMidStreamKeepsPartial: 大段传一半按暂停 → 已拉字节保留
// (状态文件里出现完成前段), 继续后完整落盘。旧版整段缓冲: 暂停取消在途
// 请求, 16MB 部分进度全部丢弃, Done 归零重拉。
func TestV320_PauseMidStreamKeepsPartial(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 8<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	// 256KB / 60ms → 8MB 约 2s 传完, 暂停可靠落在段中间
	srv := httptest.NewServer(&trickleServer{payload: payload, step: 256 << 10, delay: 60 * time.Millisecond})
	defer srv.Close()

	outDir := tmpDir(t)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetChunkMB(8); err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(srv.URL+"/trickle.bin", outDir, 1)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	// 等到段中段 (Done ≥ 1MB) 再暂停
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if tv := findTask(m.States(), id); tv != nil && tv.Done >= 1<<20 && tv.Status == "down" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	m.Pause(id)
	time.Sleep(500 * time.Millisecond) // 等 worker 退出

	// 状态文件应含完成前段 (暂停不丢已拉字节)
	b, err := os.ReadFile(filepath.Join(outDir, "trickle.bin"+stateSuffix))
	if err != nil {
		t.Fatalf("状态文件: %v", err)
	}
	var st engineState
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	var doneBytes int64
	for _, ch := range st.Chunks {
		if ch.Done {
			doneBytes += ch.End - ch.Start + 1
		}
	}
	if doneBytes < 512<<10 {
		t.Fatalf("暂停后完成前段应 ≥512KB (已拉字节不丢弃), 实际 %d 字节, chunks=%+v", doneBytes, st.Chunks)
	}
	// 前段字节已在盘上且内容正确
	f, err := os.Open(filepath.Join(outDir, "trickle.bin"))
	if err != nil {
		t.Fatal(err)
	}
	head := make([]byte, doneBytes)
	if _, err := f.ReadAt(head, 0); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	if !bytes.Equal(head, payload[:doneBytes]) {
		t.Fatal("盘上已完成前段内容与源不一致")
	}
	// 继续 → 完成 → 全文件逐字节一致
	m.Resume(id)
	tv := waitTask(t, m, id, 60*time.Second)
	if tv.Status != "done" {
		t.Fatalf("状态 = %q, 期望 done", tv.Status)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "trickle.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("最终文件不一致: got %d 字节, 期望 %d", len(got), len(payload))
	}
}

// TestV320_ChunkWriterRemovedAbort: 落盘中途任务被移除 → errTaskRemoved
// (v0.30.1 语义的流式版: 不把数据写进已删除的半截文件)。
func TestV320_ChunkWriterRemovedAbort(t *testing.T) {
	dir := t.TempDir()
	tk := &task{outPath: filepath.Join(dir, "gone.bin")}
	tk.removed = true
	cw := &chunkWriter{t: tk, start: 0}
	_, err := cw.Write([]byte("data"))
	if !errors.Is(err, errTaskRemoved) {
		t.Fatalf("错误 = %v, 期望 errTaskRemoved", err)
	}
	if _, serr := os.Stat(filepath.Join(dir, "gone.bin")); !os.IsNotExist(serr) {
		t.Fatal("removed 任务的数据不应落盘 (文件不应被创建)")
	}
}

// TestV320_DoneBytesAdvancesDuringTransfer: doneBytes 在写入时逐块推进
// (速度采样不再等段完成才跳变, 大段传输期间速度显示不归零)。
func TestV320_DoneBytesAdvancesDuringTransfer(t *testing.T) {
	dir := t.TempDir()
	tk := &task{outPath: filepath.Join(dir, "prog.bin")}
	defer tk.closeFile() // chunkWriter 打开的句柄要关, 否则 TempDir 清理失败
	cw := &chunkWriter{t: tk, start: 0}
	if _, err := cw.Write(bytes.Repeat([]byte{0x11}, 300)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, err := cw.Write(bytes.Repeat([]byte{0x22}, 200)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got := tk.doneBytes.Load(); got != 500 {
		t.Fatalf("doneBytes = %d, 期望 500 (写入即计)", got)
	}
	if cw.off != 500 {
		t.Fatalf("writer 偏移 = %d, 期望 500", cw.off)
	}
	// 盘上内容与偏移一致
	got, err := os.ReadFile(filepath.Join(dir, "prog.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 500 || got[0] != 0x11 || got[300] != 0x22 {
		t.Fatalf("落盘内容异常: len=%d", len(got))
	}
}

// TestV320_AdaptiveChunkCap64MB: 大文件自适应段上限 16MB → 64MB (流式后
// 内存峰值 8×1MB, 大段只剩每请求固定开销一个约束)。
func TestV320_AdaptiveChunkCap64MB(t *testing.T) {
	// 1GB / 8 连接 = 128MB 理想段 → 钳到 64MB
	chs := buildChunks(1<<30, 64<<20)
	if len(chs) != 16 {
		t.Fatalf("1GB/64MB 应切 16 段, got %d", len(chs))
	}
	if chs[0].end-chs[0].start+1 != 64<<20 {
		t.Fatalf("段长 = %d, 期望 64MB", chs[0].end-chs[0].start+1)
	}
}
