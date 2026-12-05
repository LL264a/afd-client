package engine

// v334_test.go — v0.34.0 回归: 第四轮逻辑审计修复。
//
//  1. Pause 清自动重试排程 (暂停的任务不再被 retryLoop 复活)
//  2. writeErr 短路 (落盘失败不罚源不重拉, doneBytes 不虚账)
//  3. 200 整份响应的总长漂移守卫 (v0.31.0 守卫的漏网分支)
//  4. loadManifest: Conns 钳制 + 单流占位段识别 (1 字节假完成)
//  5. ExtractURLs: 裸 IPv6 host 尾部 ] 保留 + 文本顺序输出
//  6. HLS 跨重启恢复 (P1: 段表重建, 不再把 m3u8 文本写进 .ts)
//  7. HLS 写盘失败 → worker 全退 (P1: 旧版无限重下挂死)

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestV334_PauseCancelsAutoRetry: 暂停压倒自动重试。
func TestV334_PauseCancelsAutoRetry(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	restore := speedup()
	defer restore()
	restore2 := swapAutoRetryBackoff([3]time.Duration{300 * time.Millisecond, 300 * time.Millisecond, 300 * time.Millisecond})
	defer restore2()

	fs := &flakyServer{payload: []byte("never arrives")}
	fs.broken.Store(true)
	srv := httptest.NewServer(fs)
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	_ = m.SetDownloadDir(tmpDir(t))
	id, err := m.StartURL(srv.URL+"/f.bin", "", 1)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	waitStatus(t, m, id, "error") // 失败
	// v0.37.9: 等「失败」与「已排自动重试」都成立再继续 ——
	// 置 error 状态与排程重试是两步, 看到 error 时 retryAt 可能还没写,
	// 整套测试跑时机器负载高会让这个前置条件随机失败 (单独跑必过)。
	// 只在本用例里等, 不改公共的 waitStatus (很多 error 用例不排重试)。
	retryDeadline := time.Now().Add(10 * time.Second)
	for {
		tk := m.task(id)
		if tk == nil {
			t.Fatal("任务应在列表")
		}
		tk.mu.Lock()
		scheduled := !tk.retryAt.IsZero()
		tk.mu.Unlock()
		if scheduled {
			break
		}
		if time.Now().After(retryDeadline) {
			t.Fatal("前置条件: 失败后应已排程自动重试")
		}
		time.Sleep(20 * time.Millisecond)
	}
	m.Pause(id)
	// 等过两个重试巡回 + 退避窗口 —— 旧版这里会被复活成 down
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tv := findTask(m.States(), id)
		if tv == nil {
			t.Fatal("暂停后任务不应消失")
		}
		if tv.Status != "error" {
			t.Fatalf("暂停后任务被 retryLoop 复活: status=%q (Pause 应清 retryAt)", tv.Status)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestV334_WriteErrNoSourcePenalty: 落盘失败短路 —— 不罚源 (旧版 6 次即停
// 用)、不整段重拉 (doneBytes 同偏移重复累计)。
func TestV334_WriteErrNoSourcePenalty(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := bytes.Repeat([]byte{0x5A}, 1<<20)
	srv := httptest.NewServer(&slowRangeServer{payload: payload, delay: 20 * time.Millisecond})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	_ = m.SetAutoRetryMax(0)
	restore := speedup()
	defer restore()
	dir := tmpDir(t)
	_ = m.SetDownloadDir(dir)
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(srv.URL+"/blocked.bin", blocker, 2)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	waitStatus(t, m, id, "error")
	tk := m.task(id)
	if tk == nil {
		t.Fatal("任务应在列表")
	}
	logs := strings.Join(tk.Logs(), "\n")
	if strings.Contains(logs, "连续失败停用") {
		t.Fatal("落盘失败不应罚源 (旧版 6 次 fails 即停用源)")
	}
	// 白盒: 源未被停用
	for _, s := range tk.sources {
		if s.down.Load() {
			t.Fatal("源不应被停用 (writeErr 与源无关)")
		}
	}
}

// TestV334_FetchRange200TotalDrift: start==0 的 200 整份响应带错总长 →
// 漂移守卫拒绝 (v0.31.0 守卫只看 Content-Range, 200 没有)。
func TestV334_FetchRange200TotalDrift(t *testing.T) {
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 副本已变更: 对首段请求回 200 整份, 总长与 expectTotal 不符
		w.Header().Set("Content-Length", "555")
		_, _ = w.Write(bytes.Repeat([]byte{0xEE}, 555))
	}))
	defer hs.Close()

	cl := NewClient()
	cw := &countingWriter{}
	n, _, err := cl.fetchRange(context.Background(), Source{URL: hs.URL}, 0, 99, "", nil, 1000, cw)
	if !errors.Is(err, errBadContentRange) {
		t.Fatalf("错误 = %v, 期望 errBadContentRange (总长漂移)", err)
	}
	if !strings.Contains(err.Error(), "总长漂移") {
		t.Fatalf("错误信息应说明漂移, got %v", err)
	}
	if n != 0 || cw.buf.Len() != 0 {
		t.Fatalf("守卫必须在写出任何字节之前生效, delivered=%d written=%d", n, cw.buf.Len())
	}
}

// TestV334_RestoreClampsConnsAndStream: 外来清单 Conns=0 钳 1; 单流占位段
// 恢复成单流而非"1 字节分段任务"。
func TestV334_RestoreClampsConnsAndStream(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	dir := tmpDir(t)
	// 手工构造清单 + 断点: Conns=0 的单流任务 (旧版清单 Stream 标志陈旧的形态)
	manifest := `[{"id":"m334","name":"s.bin","out_dir":"` + strings.ReplaceAll(dir, "\\", "\\\\") +
		`","conns":0,"stream":false,"size":100,"sources":[{"url":"http://x/s.bin","label":"X","kind":"url"}]}]`
	m0, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m0.manifestPath, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(dir, "s.bin")
	state := `{"size":100,"chunks":[{"start":0,"end":0,"done":false}]}`
	if err := os.WriteFile(outPath+stateSuffix, []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager() // 读回清单
	if err != nil {
		t.Fatal(err)
	}
	tv := findTask(m.States(), "m334")
	if tv == nil {
		t.Fatal("任务应恢复")
	}
	if tv.Conns != 1 {
		t.Fatalf("Conns=0 应钳为 1 (0 worker 僵尸), got %d", tv.Conns)
	}
	if tv.Proto != "单流下载" {
		t.Fatalf("占位段应识别为单流恢复, proto=%q (旧版变 1 字节分段任务)", tv.Proto)
	}
	if tv.Size != 100 {
		t.Fatalf("单流 size 应取状态文件的 100, got %d", tv.Size)
	}
}

// TestV334_ExtractURLsBareIPv6AndOrder: 裸 IPv6 host 的收尾 ] 保留;
// 方括号/普通匹配按文本顺序输出。
func TestV334_ExtractURLsBareIPv6AndOrder(t *testing.T) {
	urls := ExtractURLs("看 http://[::1] 这个")
	if len(urls) != 1 || urls[0] != "http://[::1]" {
		t.Fatalf("裸 IPv6 host 应完整保留, got %v", urls)
	}
	urls = ExtractURLs("a http://b.com/x c http://[2001:db8::1]:8080/y d")
	if len(urls) != 2 || urls[0] != "http://b.com/x" || urls[1] != "http://[2001:db8::1]:8080/y" {
		t.Fatalf("应按文本顺序输出, got %v", urls)
	}
}

// TestV334_HLSResumeAfterRestart: 半成品 HLS 任务跨重启恢复 (P1 钉死) ——
// 旧版恢复成普通分段任务, 续传把 m3u8 文本写进 .ts 覆盖成品。
// 白盒构造半成品态 (前 3 段 done + 截断 .ts), 确定性无竞态。
func TestV334_HLSResumeAfterRestart(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	hs := newHLSServer(6, 256*1024)
	srv := httptest.NewServer(hs.handler())
	defer srv.Close()

	dir := tmpDir(t)
	m3u8URL := hs.m3u8At(srv.URL)
	// 手工落盘"崩溃前"的状态: 清单 (HLS 标志) + 断点 (前 3 段 done) + 半成品
	manifest := `[{"id":"h334","name":"list.ts","out_dir":"` + strings.ReplaceAll(dir, "\\", "\\\\") +
		`","conns":2,"hls":true,"sources":[{"url":"` + m3u8URL + `","label":"X","kind":"url"}]}]`
	m0, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m0.manifestPath, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	chunks := make([]string, 6)
	for i := range chunks {
		d := "false"
		if i < 3 {
			d = "true"
		}
		chunks[i] = `{"start":` + itoa(i) + `,"end":` + itoa(i) + `,"done":` + d + `}`
	}
	state := `{"size":0,"chunks":[` + strings.Join(chunks, ",") + `]}`
	outPath := filepath.Join(dir, "list.ts")
	if err := os.WriteFile(outPath+stateSuffix, []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
	var partial []byte
	for i := 0; i < 3; i++ {
		partial = append(partial, hs.segments[i]...)
	}
	if err := os.WriteFile(outPath, partial, 0o644); err != nil {
		t.Fatal(err)
	}

	// 重启 → 恢复 paused → 续传到完成
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	restored := findTask(m.States(), "h334")
	if restored == nil || restored.Status != "paused" {
		t.Fatalf("应恢复 paused, got %+v", restored)
	}
	m.Resume("h334")
	waitStatus(t, m, "h334", "done")

	// 成品 = 全部段拼接 (旧版: 前 3 段后接 m3u8 文本 / 1 字节垃圾)
	var want []byte
	for _, s := range hs.segments {
		want = append(want, s...)
	}
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("续传成品与源不一致: got %d 字节, 期望 %d (m3u8 覆写特征)", len(got), len(want))
	}
}

// TestV334_HLSWriteFailureStops: HLS 写盘失败 → 写入者+worker 全退 → error
// (P1 钉死: 旧版 worker 无限重下同一段, 任务挂死、槽位泄漏、重试失效)。
func TestV334_HLSWriteFailureStops(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	hs := newHLSServer(3, 128*1024)
	srv := httptest.NewServer(hs.handler())
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	_ = m.SetAutoRetryMax(0)
	restore := speedup()
	defer restore()
	dir := tmpDir(t)
	_ = m.SetDownloadDir(dir)
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(hs.m3u8At(srv.URL), blocker, 2)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	// 旧版: 写入者退出但 worker 无限重下 → 永远到不了 error (测试超时即回归)
	waitStatus(t, m, id, "error")
	tv := findTask(m.States(), id)
	if tv == nil {
		t.Fatal("任务应在列表")
	}
}
