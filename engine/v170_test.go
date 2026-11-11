package engine

// v170_test.go — v0.17.0 回归: 失败自动重试 + 断点状态防抖 + 句柄复用。
//
//  1. 自动重试端到端: 服务器先坏 (任务级失败) 后好 → 退避到点自动重启 →
//     最终完成; 手动 Resume 清零计数; 超过上限停在失败态。
//  2. 防抖正确性: 下载全程状态文件最终一致 (完成清理无孤儿); 暂停时
//     强制落盘 (状态文件存在且可解析, resume 接得上)。
//  3. 句柄复用无回归: 下载内容逐字节正确 (全套既有下载测试共同覆盖)。

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// flakyServer: 前 failMillis 内所有 Range 请求回 500, 之后正常供流。
type flakyServer struct {
	payload     []byte
	brokenUntil time.Time
	broken      atomic.Bool
	reqCount    atomic.Int64
}

func (fs *flakyServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fs.reqCount.Add(1)
	total := int64(len(fs.payload))
	start, end := int64(0), total-1
	hasRange := false
	if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
		hasRange = true
		parts := strings.SplitN(strings.TrimPrefix(rng, "bytes="), "-", 2)
		if v, err := parseI64(parts[0]); err == nil {
			start = v
		}
		if len(parts) == 2 && parts[1] != "" {
			if v, err := parseI64(parts[1]); err == nil {
				end = v
			}
		}
	}
	if r.Method == http.MethodHead {
		// 探测 (HEAD) 永远放行 —— 宕机只影响数据面 (GET), 任务创建不走不下去。
		// (真服务器宕机时 HEAD+Range 与 GET 一并 500, 纯 HEAD 探测降级单流,
		// 那条链路由 broken 窗口自然覆盖。)
		if hasRange {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", total-1, total))
			w.WriteHeader(http.StatusPartialContent)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(total))
		w.Header().Set("Accept-Ranges", "bytes")
		return
	}
	if fs.broken.Load() {
		http.Error(w, "simulated outage", http.StatusInternalServerError)
		return
	}
	if start >= total {
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if end >= total {
		end = total - 1
	}
	if hasRange {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		// 无 Range 头 = 单流全量, 真服务器回 200
		w.WriteHeader(http.StatusOK)
	}
	_, _ = w.Write(fs.payload[start : end+1])
}

// waitStatus: 轮询到任务进入指定状态 (或超时)。
func waitStatus(t *testing.T, m *Manager, id string, statuses ...string) TaskView {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		for _, st := range m.States() {
			if st.ID != id {
				continue
			}
			for _, s := range statuses {
				if st.Status == s {
					// v0.25.4: done 的语义含完成收尾 (断点清理/哈希起算/
					// 历史入账统一在 finisher) —— 等收尾标志, 否则断言
					// 收尾产物的用例会和收尾赛跑。
					if s == "done" {
						if tk := m.task(id); tk == nil || !tk.finished.Load() {
							break
						}
					}
					return st
				}
			}
		}
		time.Sleep(60 * time.Millisecond)
	}
	t.Fatalf("30s 内未进入 %v", statuses)
	return TaskView{}
}

// speedup: 测试节奏注入 (内部退避/巡回 tick/段间隔全部毫秒级)。
// v0.33.0: 节奏变量原子化后经 Store 改写 —— 泄漏 goroutine 的读取不再竞态。
func speedup() func() {
	oldB, oldT, oldG := chunkRetryBackoff.Load(), retryTick.Load(), chunkRetryGap.Load()
	chunkRetryBackoff.Store(int64(5 * time.Millisecond))
	retryTick.Store(int64(50 * time.Millisecond))
	chunkRetryGap.Store(int64(5 * time.Millisecond))
	return func() {
		chunkRetryBackoff.Store(oldB)
		retryTick.Store(oldT)
		chunkRetryGap.Store(oldG)
	}
}

// swapAutoRetryBackoff: 测试注入退避表 (原子指针, 同 speedup 理由)。
func swapAutoRetryBackoff(tbl [3]time.Duration) func() {
	old := autoRetryBackoffPtr.Load()
	autoRetryBackoffPtr.Store(&tbl)
	return func() { autoRetryBackoffPtr.Store(old) }
}

// TestV170_AutoRetryRecovers: 宕机 1.2s (内部重试预算被注入压缩到毫秒级,
// 必然任务级失败) → 退避到点自动重启 (此时已恢复) → 完成。
func TestV170_AutoRetryRecovers(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	restore := speedup()
	defer restore()
	restore2 := swapAutoRetryBackoff([3]time.Duration{300 * time.Millisecond, 600 * time.Millisecond, 900 * time.Millisecond})
	defer restore2()

	payload := make([]byte, 2<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	fs := &flakyServer{payload: payload}
	fs.broken.Store(true)
	srv := httptest.NewServer(fs)
	defer srv.Close()
	time.AfterFunc(1200*time.Millisecond, func() { fs.broken.Store(false) })

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(srv.URL+"/f.bin", "", 2)
	if err != nil {
		t.Fatal(err)
	}

	// 中途应看到 retry_in > 0 (排程成功)
	sawRetryIn := false
	deadline := time.Now().Add(30 * time.Second)
	var last TaskView
	for time.Now().Before(deadline) {
		for _, st := range m.States() {
			if st.ID != id {
				continue
			}
			last = st
			if st.Status == "error" && st.RetryIn > 0 {
				sawRetryIn = true
			}
		}
		if last.Status == "done" && last.ID == id {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if last.Status != "done" {
		t.Fatalf("自动重试后应完成, got %s err=%s", last.Status, last.Error)
	}
	if !sawRetryIn {
		t.Fatal("失败态期间应出现 retry_in > 0 (UI 倒计时数据源)")
	}
	// 内容逐字节正确
	got, err := os.ReadFile(last.Path)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("内容不符: %v len=%d", err, len(got))
	}
}

// TestV170_AutoRetryGivesUp: 服务器一直坏 → 3 次自动重试后停在失败态
// (不再有 retry_in), 手动 Resume 清零计数重新进入退避。
func TestV170_AutoRetryGivesUp(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	restore := speedup()
	defer restore()
	restore2 := swapAutoRetryBackoff([3]time.Duration{200 * time.Millisecond, 200 * time.Millisecond, 200 * time.Millisecond})
	defer restore2()

	// HEAD 探测放行 (任务建得出来), GET 永远 500 (数据面死透)
	fs := &flakyServer{payload: []byte("never arrives")}
	fs.broken.Store(true)
	srv := httptest.NewServer(fs)
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(srv.URL+"/f.bin", "", 1)
	if err != nil {
		t.Fatal(err)
	}

	// 等到 retry_in 归零且仍是 error (3 次退避都走完)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		st := waitStatus(t, m, id, "error")
		if st.RetryIn == 0 {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	st := waitStatus(t, m, id, "error")
	if st.RetryIn != 0 {
		t.Fatalf("3 次重试后应放弃 (retry_in=0), got %d", st.RetryIn)
	}

	// 手动继续 → 计数清零 → 再次进入退避 (retry_in > 0 重现)
	m.Resume(id)
	deadline = time.Now().Add(10 * time.Second)
	reentered := false
	for time.Now().Before(deadline) {
		for _, s := range m.States() {
			if s.ID == id && s.Status == "error" && s.RetryIn > 0 {
				reentered = true
			}
		}
		if reentered {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if !reentered {
		t.Fatal("手动继续后应重新进入自动重试退避 (计数清零)")
	}
}

// TestV170_SaveStateDebounce: 下载完成 → 状态文件被清理且防抖尾部不会
// 复活孤儿; 暂停 → 强制落盘, 状态文件存在且解析正确。
func TestV170_SaveStateDebounce(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 2<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(srv.URL+"/f.bin", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, m, id, "done")
	// 等防抖尾部 (500ms) + 一点余量 → 孤儿检查
	time.Sleep(900 * time.Millisecond)
	if _, err := os.Stat(st.Path + stateSuffix); !os.IsNotExist(err) {
		t.Fatal("完成后状态文件应被清理 (防抖尾部不得复活孤儿)")
	}

	// 暂停强制落盘: 1MB 分段 × 2 (SetChunkMB 只影响新建任务), 限速 512KB/s
	// → 第 1 段 ~2s 完成 (Done 跳到 1MB) → Pause; 状态文件应含已完成的段。
	rl := NewRateLimiter(512 << 10)
	m.cl.setRateLimiter(rl)
	if err := m.SetChunkMB(1); err != nil {
		t.Fatal(err)
	}
	start2 := time.Now()
	id2, err := m.StartURL(srv.URL+"/g.bin", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	var seq []string
	for time.Now().Before(deadline) {
		for _, s := range m.States() {
			if s.ID == id2 {
				cur := fmt.Sprintf("%s done=%d @%.1fs", s.Status, s.Done, time.Since(start2).Seconds())
				if n := len(seq); n == 0 || seq[n-1] != cur {
					seq = append(seq, cur)
				}
				if s.Status == "down" && s.Done > 512<<10 {
					goto paused
				}
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("10s 内下载进度未过 512KB, 状态序列: %v", seq)
paused:
	m.Pause(id2)
	// v0.30.1: Pause 与"最后一段已在内存"存在合法竞速 —— 段落盘后任务直接
	// done (数据已到, 落盘无损)。此时断点文件已被清理, 断言分支化。
	st2 := waitStatus(t, m, id2, "paused", "done")
	if st2.Status == "done" {
		t.Log("暂停时任务恰好完成 (最后一段已在途) — done 分支, 跳过断点断言")
		m.Remove(id2)
		return
	}
	b, err := os.ReadFile(st2.Path + stateSuffix)
	if err != nil {
		t.Fatalf("暂停后状态文件应同步落盘: %v", err)
	}
	var snap struct {
		Size   int64 `json:"size"`
		Chunks []struct {
			Start int64 `json:"start"`
			Done  bool  `json:"done"`
		} `json:"chunks"`
	}
	if json.Unmarshal(b, &snap) != nil || snap.Size != 2<<20 {
		t.Fatalf("状态文件解析/大小不符: %v size=%d", err, snap.Size)
	}
	doneChunks := 0
	for _, c := range snap.Chunks {
		if c.Done {
			doneChunks++
		}
	}
	if doneChunks == 0 {
		t.Fatal("状态文件里应有已完成的段")
	}
	// 收尾: 别让任务挂着
	m.Remove(id2)
}
