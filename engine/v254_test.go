package engine

// v254_test.go — v0.25.4 IDM 全功能对照修复回归。
//
// 对标 IDM 的下载核心行为, 每个用例钉死一个此前的真实 bug:
//   1. 续传校验: 服务器文件已变更 (ETag 变/大小变) → 断点作废重下,
//      不许拼出"前半旧文件后半新文件"的损坏物 (IDM If-Range 语义)
//   2. 单流短收: Content-Length 与实收不符 → 判失败重试, 不把半截文件
//      静默标成"已完成"
//   3. 单流暂停: size 未知的单流任务暂停态必须是 paused (旧版任何时刻
//      都报 done → 完成后关机误触发 / 恢复任务无法继续), 且暂停真的
//      停得下来 (不是等整个响应体拉完)
//   4. 完成幂等: 多连接任务完成收尾只跑一次 (旧版每个空闲 worker 各记
//      一条历史)
//   5. 连接数钳制: UI 传 100 → 引擎收到 IDM 同款上限 32
//   6. 队列满不抢跑: 自定义队列并发上限不被 pump 兜底分支突破
//   7. busy 泄漏: 上一代 worker 泄漏的段占用在 launch 时清掉, 暂停→继续
//      竞态不再把任务卡死在"差一段"

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- 测试服务器 -------------------------------------------------------------

// mutableFileServer: 内容可换的 Range 服务器 (ETag 随内容变) —— 续传校验用。
type mutableFileServer struct {
	mu      sync.Mutex
	payload []byte
	etag    string
	delay   time.Duration // 每次 GET 的人为延迟 (让"下到一半"可稳定观测)
}

func etagOf(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}

func (s *mutableFileServer) set(b []byte) {
	s.mu.Lock()
	s.payload = b
	s.etag = etagOf(b)
	s.mu.Unlock()
}

func (s *mutableFileServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	payload, etag := s.payload, s.etag
	s.mu.Unlock()
	total := int64(len(payload))
	w.Header().Set("ETag", etag)
	w.Header().Set("Accept-Ranges", "bytes")
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
		return
	}
	if s.delay > 0 {
		time.Sleep(s.delay)
	}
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
		if start >= total {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if end >= total {
			end = total - 1
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
	_, _ = w.Write(payload)
}

// delayRangeServer: multiRangeServer + 每 Range 请求人为延迟 (让"下到一半"
// 成为可稳定观测的窗口)。
type delayRangeServer struct {
	payload []byte
	delay   time.Duration
}

func (s *delayRangeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	total := int64(len(s.payload))
	w.Header().Set("Accept-Ranges", "bytes")
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
		return
	}
	time.Sleep(s.delay)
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
		if start >= total {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if end >= total {
			end = total - 1
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(s.payload[start : end+1])
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
	_, _ = w.Write(s.payload)
}

// lyingLengthServer: 探测时报大 (CL=probeSize), 真下载报小 (CL=actualSize
// + 干净 EOF) —— 复现"探测和下载之间文件变了/CL 撒谎"的单流短收。
type lyingLengthServer struct {
	probeSize  int64
	actualBody []byte
}

func (s *lyingLengthServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.FormatInt(s.probeSize, 10))
		return
	}
	if r.Header.Get("Range") != "" {
		// 探测路径 (probeHead/probeGet 只看响应头)
		w.Header().Set("Content-Length", strconv.FormatInt(s.probeSize, 10))
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(int64(len(s.actualBody)), 10))
	_, _ = w.Write(s.actualBody)
}

// probeBlindGateServer: 探测全挂 (HEAD/带 Range 的 GET 都 500), 纯 GET 正常
// —— 复现"探测失败降级单流 (size 未知)"路径。body 先吐 firstBytes 再挂起,
// close(gate) 后吐完全部。
type probeBlindGateServer struct {
	payload    []byte
	firstBytes int
	gate       chan struct{}
	mu         sync.Mutex
	released   bool
}

func (s *probeBlindGateServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead || r.Header.Get("Range") != "" {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	// 先吐首块再挂起 —— "下到一半"成为可观测状态
	_, _ = w.Write(s.payload[:s.firstBytes])
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	s.mu.Lock()
	released := s.released
	s.mu.Unlock()
	if !released {
		<-s.gate
	}
	_, _ = w.Write(s.payload[s.firstBytes:])
}

// gatedRangeServer: HEAD 正常应答 (探测过), GET 挂到 gate 放行 —— 队列/槽位
// 占位用。
type gatedRangeServer struct {
	payload []byte
	gate    chan struct{}
	once    sync.Once
}

func (s *gatedRangeServer) release() { s.once.Do(func() { close(s.gate) }) }

func (s *gatedRangeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	total := int64(len(s.payload))
	w.Header().Set("Accept-Ranges", "bytes")
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
		return
	}
	// 探测请求 (probeGet 固定 bytes=0-0) 直接应答, 只挡真正的下载抓取
	if r.Header.Get("Range") == "bytes=0-0" {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", total))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(s.payload[:1])
		return
	}
	<-s.gate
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
		if start >= total {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if end >= total {
			end = total - 1
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(s.payload[start : end+1])
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
	_, _ = w.Write(s.payload)
}

// --- 小工具 -----------------------------------------------------------------

func randBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func shaOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func fileBytes(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("读 %s: %v", p, err)
	}
	return b
}

// waitDoneBytes: 轮询到任务已下字节进入 (min,max) 区间。
func waitDoneBytes(t *testing.T, m *Manager, id string, min, max int64) TaskView {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var lastErr string
	for time.Now().Before(deadline) {
		for _, st := range m.States() {
			if st.ID == id {
				if st.Done >= min && st.Done < max {
					return st
				}
				// 探测失败降级的任务创建时自带 errStr (launch 后清除),
				// 出字前后都可能短暂 error —— 只记不判, 超时兜底。
				if st.Status == "error" {
					lastErr = st.Error
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("30s 内未下到目标区间 (lastErr=%q)", lastErr)
	return TaskView{}
}

// waitStatusStays: 状态在窗口期内保持 expect (被突破即失败)。
func waitStatusStays(t *testing.T, m *Manager, id, expect string, window time.Duration) {
	t.Helper()
	deadline := time.Now().Add(window)
	for time.Now().Before(deadline) {
		for _, st := range m.States() {
			if st.ID == id && st.Status != expect && st.Status != "done" {
				t.Fatalf("状态 %q 在 %v 窗口内变成了 %q", expect, window, st.Status)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// --- 用例 -------------------------------------------------------------------

// 1. 续传校验: 断点续传前服务器文件被换 (同大小, ETag 变) → 断点作废重下,
// 最终文件是完整的新内容。
func TestV254_ResumeValidationResetsOnServerChange(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	oldPayload := randBytes(t, 4<<20)
	newPayload := randBytes(t, 4<<20)
	srv := &mutableFileServer{payload: oldPayload, etag: etagOf(oldPayload), delay: 100 * time.Millisecond}
	ts := httptest.NewServer(srv)
	defer ts.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetChunkMB(1); err != nil { // 1MB × 4 段
		t.Fatal(err)
	}
	id, err := m.StartURL(ts.URL+"/f.bin", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	// 下到一半 (至少一段完成) 即暂停
	waitDoneBytes(t, m, id, 1<<20, 4<<20)
	m.Pause(id)
	// 服务器换文件: 大小相同, 内容与 ETag 不同
	srv.set(newPayload)
	m.Resume(id)
	st := waitTask(t, m, id, 30*time.Second)
	if st.Status != "done" {
		t.Fatalf("状态=%q err=%q", st.Status, st.Error)
	}
	if got := shaOf(fileBytes(t, st.Path)); got != shaOf(newPayload) {
		// 旧版此处拼出 [旧段+新段] 的损坏文件
		t.Fatalf("续传拼出损坏文件 (期望新内容 sha)")
	}
	logsView := m.TaskDetail(st.ID) // v0.35.0: Logs 拆出 States, 经 TaskDetail 取
	logged := strings.Join(logsView.Logs, "\n")
	if !strings.Contains(logged, "断点已重置") {
		t.Fatalf("日志应有重置记录: %v", logsView.Logs)
	}
}

// 2. 单流短收: CL 撒谎 (探测 2MB, 实收 1MB 干净 EOF) → 判失败, 不标 done。
func TestV254_StreamShortReadFails(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	restore := speedup()
	defer restore()

	half := randBytes(t, 1<<20)
	srv := httptest.NewServer(&lyingLengthServer{probeSize: 2 << 20, actualBody: half})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(srv.URL+"/f.bin", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	st := waitTask(t, m, id, 30*time.Second)
	if st.Status != "error" {
		t.Fatalf("短收应判失败, got %q (旧版会把半截文件标成已完成)", st.Status)
	}
	if !strings.Contains(st.Error, "短收") {
		t.Fatalf("错误应说明短收: %q", st.Error)
	}
}

// 3. size 未知的单流任务: 暂停态 = paused (不是 done), 且暂停真的断流。
func TestV254_StreamUnknownSizePauseWorks(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)

	payload := randBytes(t, 2<<20)
	gate := make(chan struct{})
	srv := &probeBlindGateServer{payload: payload, firstBytes: 64 << 10, gate: gate}
	ts := httptest.NewServer(http.HandlerFunc(srv.ServeHTTP))
	defer ts.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(ts.URL+"/f.bin", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	// 探测失败降级单流 (size 未知) → 首字节已到
	waitDoneBytes(t, m, id, 1, 1<<40)
	m.Pause(id)
	if st := waitStatus(t, m, id, "paused"); st.Status != "paused" {
		t.Fatalf("暂停后应为 paused, got %q (旧版误报 done)", st.Status)
	}
	// 放行后暂停要真的停住流 (不把剩余 body 拉完)
	close(gate)
	time.Sleep(300 * time.Millisecond)
	if st := m.task(id); st != nil {
		st.mu.Lock()
		done := len(st.chunks) > 0 && st.chunks[0].done
		st.mu.Unlock()
		if done {
			t.Fatal("暂停后不应继续把流拉完")
		}
	}
	// 继续 → 从头完整下载
	m.Resume(id)
	st := waitTask(t, m, id, 30*time.Second)
	if st.Status != "done" {
		t.Fatalf("状态=%q err=%q logs=%v", st.Status, st.Error, m.TaskDetail(st.ID).Logs)
	}
	if got := shaOf(fileBytes(t, st.Path)); got != shaOf(payload) {
		t.Fatal("续传后文件内容不符")
	}
}

// 4. 完成幂等: 4 段 × 4 连接的任务, 历史恰好记 1 条 (旧版记 N 条)。
func TestV254_SingleCompletionEpilogue(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := randBytes(t, 4<<20)
	ts := httptest.NewServer(&delayRangeServer{payload: payload, delay: 15 * time.Millisecond})
	defer ts.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetChunkMB(1); err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(ts.URL+"/f.bin", "", 4)
	if err != nil {
		t.Fatal(err)
	}
	waitTask(t, m, id, 30*time.Second)
	// 等收尾彻底结束 (finished 标志) 再对账
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if tk := m.task(id); tk != nil && tk.finished.Load() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	hist := m.History()
	n := 0
	for _, e := range hist {
		if e.ID == id {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("同一任务历史应恰好 1 条, got %d (旧版每个空闲 worker 记一条)", n)
	}
}

// 5. 连接数钳制: UI 传 100 → 引擎收到 32。
func TestV254_ConnsClamped(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := randBytes(t, 1<<20)
	ts := httptest.NewServer(&multiRangeServer{payload: payload})
	defer ts.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(ts.URL+"/f.bin", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, m, id, "down", "done")
	if st.Conns != MaxConnsPerTask {
		t.Fatalf("连接数应钳到 %d, got %d", MaxConnsPerTask, st.Conns)
	}
	waitTask(t, m, id, 30*time.Second)
}

// 6. 队列满不抢跑: slowq 并发=1, 占住后另一个 slowq 任务必须老实排队
// (旧版 pump 兜底分支会无视队满强行启动)。
//
// 编排: 先用两个占位任务把全局 (2) 占满 → id2/id3 只能排队 → 移入 slowq →
// 逐个释放占位: 第一个空位给 id2 (挂住, 占满 slowq); 第二个空位出现时
// "全局有余位 + slowq 已满" 同时成立 —— 这正是守卫分支的判定条件。
func TestV254_QueueFullDoesNotSteal(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := randBytes(t, 1<<20)

	mk := func() (*httptest.Server, *gatedRangeServer) {
		g := make(chan struct{})
		s := &gatedRangeServer{payload: payload, gate: g}
		return httptest.NewServer(s), s
	}
	ts1, s1 := mk()
	defer ts1.Close()
	ts2, s2 := mk()
	defer ts2.Close()
	ts3, s3 := mk()
	defer ts3.Close()
	ts4, s4 := mk()
	defer ts4.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetMaxConcurrent(2); err != nil {
		t.Fatal(err)
	}
	if err := m.AddQueue("slowq", 1); err != nil {
		t.Fatal(err)
	}
	// 两个占位任务占满全局, 让 id2/id3 创建即排队
	id1, err := m.StartURL(ts1.URL+"/h1.bin", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, m, id1, "down")
	idh, err := m.StartURL(ts2.URL+"/h2.bin", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, m, idh, "down")

	// 目标任务: 全局满 → 排队 → 移入 slowq (limit 1)
	id2, err := m.StartURL(ts3.URL+"/b.bin", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetTaskQueue(id2, "slowq"); err != nil {
		t.Fatal(err)
	}
	id3, err := m.StartURL(ts4.URL+"/c.bin", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetTaskQueue(id3, "slowq"); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, m, id2, "queued")
	waitStatus(t, m, id3, "queued")

	// 释放占位1 → 空位被 id2 拿走 (挂住, 占满 slowq)
	s1.release()
	waitStatus(t, m, id2, "down")
	waitTask(t, m, id1, 30*time.Second)
	// 释放占位2 → 全局再次有余位, 但 slowq 已满 → id3 必须继续排队
	s2.release()
	waitTask(t, m, idh, 30*time.Second)
	waitStatusStays(t, m, id3, "queued", 500*time.Millisecond)

	// 放行 id2 → id3 依次开跑
	s3.release()
	waitStatus(t, m, id3, "down")
	waitTask(t, m, id2, 30*time.Second)
	s4.release()
	waitTask(t, m, id3, 30*time.Second)
}

// 7. busy 泄漏: 上一代泄漏的段占用必须在 launch 清掉 —— 暂停→继续竞态
// 不再把任务卡死在"差一段"。
func TestV254_LaunchClearsStaleBusy(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	restore := speedup()
	defer restore()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	// 白盒: 手工建任务 (源不可达没关系 —— 只验证占用被清、worker 能领到段)
	tk := m.newTask("t254", "f.bin", "", filepath.Join(tmpDir(t), "f.bin"), 1,
		[]Source{{URL: "http://127.0.0.1:1/x.bin", Kind: "url"}},
		1<<20, buildChunks(1<<20, 1<<20))
	tk.chunkSize = 1 << 20
	tk.chunks[0].busy = true // 模拟上一代 worker 泄漏的占用
	tk.paused = true
	m.mu.Lock()
	m.tasks[tk.id] = tk
	m.order = append(m.order, tk.id)
	m.mu.Unlock()

	m.Resume(tk.id)
	// launch 清了占用 → worker 能领段 (领走也算清了); 旧版这段永远
	// 没人领, busy 恒为 true, 任务卡死。
	deadline := time.Now().Add(5 * time.Second)
	cleared := false
	for time.Now().Before(deadline) {
		tk.mu.Lock()
		cleared = !tk.chunks[0].busy || tk.chunks[0].done || tk.errStr != ""
		tk.mu.Unlock()
		if cleared {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	m.Pause(tk.id)
	m.Remove(tk.id)
	if !cleared {
		t.Fatal("launch 应清掉上一代泄漏的 busy 占用 (任务已卡死)")
	}
}

// 8. 移除任务后, 半成品文件可被删除 (句柄已归还, Windows 不锁)。
func TestV254_RemoveReleasesFileHandle(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := randBytes(t, 4<<20)
	ts := httptest.NewServer(&delayRangeServer{payload: payload, delay: 60 * time.Millisecond})
	defer ts.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetChunkMB(1); err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(ts.URL+"/f.bin", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	// 等首段落盘 (文件存在 = 句柄已开), 下载中途移除
	p := filepath.Join(m.DownloadDir(), "f.bin")
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(p); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	m.Remove(id)
	time.Sleep(200 * time.Millisecond) // worker 收尾
	// 半成品保留 (Remove 语义), 但句柄必须已释放 —— Windows 下句柄未关
	// 这一步会报 sharing violation
	if err := os.Remove(p); err != nil {
		t.Fatalf("移除任务后半成品应可删除 (句柄未释放?): %v", err)
	}
}

// --- v0.25.5 任务先行 (批量导入列表即时可见) ---------------------------------
//
// 旧版 StartURLBatch 每条先同步探测 (每源最长 20s, 8 路分波) 才建任务 ——
// 点下载后列表长时间空白 (批量越大/链路越慢越久), 用户以为任务没创建。
// 新版任务以 probing 态立即入列, 探测转后台, 定型后自动启动。

// blockingHeadServer: HEAD (探测第一步) 挂到 gate —— 制造稳定可观测的
// "探测进行中"窗口; GET 正常供 Range。
type blockingHeadServer struct {
	payload []byte
	gate    chan struct{}
}

func (s *blockingHeadServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	total := int64(len(s.payload))
	w.Header().Set("Accept-Ranges", "bytes")
	if r.Method == http.MethodHead {
		<-s.gate
		w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
		return
	}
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
		if start >= total {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if end >= total {
			end = total - 1
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(s.payload[start : end+1])
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
	_, _ = w.Write(s.payload)
}

// 1. 批量创建即时入列: StartURLBatch 不被探测阻塞, 三条任务立刻都在列表
// 里 (probing); 放行探测后全部自动下载完成, 大小按探测回填。
func TestV255_BatchTasksVisibleImmediately(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := randBytes(t, 1<<20)

	mk := func() (*httptest.Server, chan struct{}) {
		g := make(chan struct{})
		return httptest.NewServer(&blockingHeadServer{payload: payload, gate: g}), g
	}
	ts1, g1 := mk()
	defer ts1.Close()
	ts2, g2 := mk()
	defer ts2.Close()
	ts3, g3 := mk()
	defer ts3.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	outDir := tmpDir(t)
	start := time.Now()
	results := m.StartURLBatch([]string{ts1.URL + "/a.bin", ts2.URL + "/b.bin", ts3.URL + "/c.bin"}, outDir, 8)
	if len(results) != 3 {
		t.Fatalf("results=%d", len(results))
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("批量创建被探测阻塞 (%v) —— 任务应先行入列", time.Since(start))
	}
	for _, r := range results {
		if r.ID == "" {
			t.Fatalf("任务应立即创建 (ID 为空): %+v", r)
		}
		if st := waitStatus(t, m, r.ID, "probing"); st.Status != "probing" {
			t.Fatalf("任务 %s 应处于探测中, got %q", r.ID, st.Status)
		}
	}
	// 放行探测 → 定型 (分段) → 自动下载完成
	close(g1)
	close(g2)
	close(g3)
	for _, r := range results {
		st := waitTask(t, m, r.ID, 30*time.Second)
		if st.Status != "done" {
			t.Fatalf("%s 状态=%q err=%q", r.ID, st.Status, st.Error)
		}
		if st.Size != int64(len(payload)) {
			t.Fatalf("%s size=%d, 期望探测回填 %d", r.ID, st.Size, len(payload))
		}
	}
}

// 2. 探测失败降级照常启动: 不可达 URL → probing → 降级单流并开跑
// (down/error 都算"活了的任务", 不许卡在 probing)。
func TestV255_ProbeFailFallbackStarts(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL("http://127.0.0.1:1/nx.bin", tmpDir(t), 1)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, st := range m.States() {
			if st.ID != id {
				continue
			}
			if st.Status == "down" || st.Status == "error" {
				m.Pause(id)
				m.Remove(id)
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("15s 内未从 probing 转入运行/失败 (降级单流未启动)")
}

// 3. 重复添加不再整批被拒 (IDM 语义: 再加一条, auto-rename 改名);
// overwrite 策略仍拒绝 —— 覆盖在跑任务的文件两边都坏。
func TestV255_ReAddSameURLRenames(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := randBytes(t, 1<<20)
	ts := httptest.NewServer(&multiRangeServer{payload: payload})
	defer ts.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	outDir := tmpDir(t)
	id1, err := m.StartURL(ts.URL+"/a.bin", outDir, 1)
	if err != nil {
		t.Fatal(err)
	}
	m.Pause(id1) // 任务 #1 暂停 (非 done) —— 旧版这里会把重复添加整批拒掉
	time.Sleep(80 * time.Millisecond)

	// auto-rename (默认): 再加同 URL → 改名创建, 不报错
	id2, err := m.StartURL(ts.URL+"/a.bin", outDir, 1)
	if err != nil {
		t.Fatalf("重复添加应改名创建, 却报错: %v", err)
	}
	st2 := waitTask(t, m, id2, 30*time.Second)
	if st2.Status != "done" || !strings.Contains(st2.Path, "a (1).bin") {
		t.Fatalf("重复添加应落到 a (1).bin: status=%q path=%q", st2.Status, st2.Path)
	}
	// overwrite: 仍拒绝 (任务 #1 暂停中占着 a.bin —— 覆盖它两边都坏)
	if _, err := m.StartURLAs(ts.URL+"/a.bin", "a.bin", outDir, 1, "overwrite"); err == nil {
		t.Fatal("overwrite 策略应拒绝与在跑/暂停任务同路径的创建")
	}
	m.Pause(id2)
	m.Remove(id1)
	m.Remove(id2)
}
