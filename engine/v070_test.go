package engine

// v070_test.go — v0.7.0 回归测试: 下载韧性。
//
//  1. 并发写断点状态文件 → 内容不能被写坏 (两个 worker 同时写 → 截断 →
//     重启后任务恢复不了; 且取快照与写盘必须同锁, 否则落盘的是旧状态)
//  2. 自适应拆段: 服务器只传得动小段 (慢链路 + 写超时的替身) → 客户端
//     应把段拆小后下完, 而不是反复重试到失败
//  3. 源健康度: 坏源连续失败后应被标记停用, 且暴露给 UI

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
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

// --- 1. 并发写状态文件 ------------------------------------------------------

// TestV070_SaveState_ConcurrentWritesStayValid: 多个 worker 同时完成分段时,
// 断点状态文件必须始终是合法 JSON —— 之前并发写会把内容截断, 重启后任务
// 静默恢复不了 (实测: `{"size":...}165823,"done":false}]}`)。
func TestV070_SaveState_ConcurrentWritesStayValid(t *testing.T) {
	useTempConfig(t)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(tmpDir(t), "cc.bin")
	tk := m.newTask("t1", "cc.bin", "", outPath, 8, nil, 8<<20, buildChunks(8<<20, 1<<20))

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tk.mu.Lock()
			tk.chunks[i%len(tk.chunks)].done = true
			tk.mu.Unlock()
			tk.saveState()
		}(i)
	}
	wg.Wait()

	b, err := os.ReadFile(outPath + stateSuffix)
	if err != nil {
		t.Fatalf("读状态文件: %v", err)
	}
	var st engineState
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatalf("状态文件被并发写坏了: %v\n内容: %s", err, string(b))
	}
	if len(st.Chunks) != 8 {
		t.Fatalf("分段数 = %d, 期望 8", len(st.Chunks))
	}
	if st.Size != 8<<20 {
		t.Fatalf("size = %d, 期望 %d", st.Size, 8<<20)
	}
}

// TestV070_SaveState_LastSnapshotWins: 并发落盘时, 最终文件必须是**最新**
// 快照 —— 取快照与写盘分开会出现"旧快照后写"覆盖掉新状态 (恢复后进度倒退)。
func TestV070_SaveState_LastSnapshotWins(t *testing.T) {
	useTempConfig(t)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(tmpDir(t), "snap.bin")
	tk := m.newTask("t1", "snap.bin", "", outPath, 2, nil, 4<<20, buildChunks(4<<20, 1<<20))

	// A: 立刻落盘 (快照可能只含 chunk0)
	// B: 先标记 chunk1 再落盘 (快照含 chunk0+chunk1)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		tk.mu.Lock()
		tk.chunks[0].done = true
		tk.mu.Unlock()
		tk.saveState()
	}()
	go func() {
		defer wg.Done()
		time.Sleep(2 * time.Millisecond)
		tk.mu.Lock()
		tk.chunks[1].done = true
		tk.mu.Unlock()
		tk.saveState()
	}()
	wg.Wait()

	b, err := os.ReadFile(outPath + stateSuffix)
	if err != nil {
		t.Fatal(err)
	}
	var st engineState
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatalf("状态文件非法: %v", err)
	}
	done := 0
	for _, c := range st.Chunks {
		if c.Done {
			done++
		}
	}
	if done < 2 {
		t.Fatalf("落盘只含 %d 个已完成分段, 期望 ≥ 2 (旧快照覆盖了新状态)", done)
	}
}

// --- 2. 自适应拆段 ----------------------------------------------------------

// cappedRangeServer: 只传得动 limit 字节以内的分段; 更大的分段一律
// "传到一半就断" —— 模拟慢链路 + 服务器写超时 (AFD 面板 WriteTimeout 60s:
// 8MB 分段在低于 ~136KB/s 的链路上永远传不完)。
type cappedRangeServer struct {
	payload []byte
	limit   int64
	hits    atomic.Int64
}

func (s *cappedRangeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	total := int64(len(s.payload))
	if r.Method == http.MethodHead {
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
		if end >= total {
			end = total - 1
		}
		if end < start {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		n := end - start + 1
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.WriteHeader(http.StatusPartialContent)
		if n > s.limit {
			// 传到一半就断 —— 客户端看到的就是"短读"
			s.hits.Add(1)
			_, _ = w.Write(s.payload[start : start+s.limit/2])
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			// 断连: 用 panic(ErrAbortHandler) 静默中断
			panic(http.ErrAbortHandler)
		}
		s.hits.Add(1)
		_, _ = w.Write(s.payload[start : end+1])
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
	_, _ = w.Write(s.payload)
}

// TestV070_AdaptiveSplit_CompletesOnSlowLink: 服务器只传得动 1MB 的段 →
// 客户端必须把段拆小后下完 (而不是反复重试同一个大段直到任务失败)。
func TestV070_AdaptiveSplit_CompletesOnSlowLink(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 6<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	rs := &cappedRangeServer{payload: payload, limit: 1 << 20}
	srv := httptest.NewServer(rs)
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetChunkMB(4); err != nil { // 4MB 分段 → 2 段, 都超过 1MB 上限
		t.Fatal(err)
	}
	outDir := tmpDir(t)
	id, err := m.StartURL(srv.URL+"/slow.bin", outDir, 2)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	st := waitTask(t, m, id, 60*time.Second)
	if st.Status != "done" {
		t.Fatalf("状态 = %q err=%q, 期望 done (应把段拆小后下完)", st.Status, st.Error)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "slow.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(got) != sha256.Sum256(payload) {
		t.Fatal("拆段下载的内容与源不一致")
	}
	// 拆过段 → 分段数应多于最初的 2 段
	if len(taskChunks(m, id)) <= 2 {
		t.Fatalf("分段数 = %d, 期望 > 2 (应发生自适应拆分)", len(taskChunks(m, id)))
	}
}

// --- 3. 源健康度 ------------------------------------------------------------

// TestV070_SourceHealth_ExposesFailingSource: 坏源连续失败 → 引擎应把它
// 标记为停用, 并通过 health 暴露给 UI。
func TestV070_SourceHealth_ExposesFailingSource(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 2<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	// 坏源: 探测时正常 (第一次 GET 回 206), 真正取数据时失败 —— 探不出问题的源
	var gets atomic.Int64
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.Itoa(2<<20))
			return
		}
		if gets.Add(1) == 1 { // 探测那一次 → 正常
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", 2<<20))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(make([]byte, 1))
			return
		}
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer bad.Close()
	good := httptest.NewServer(&multiRangeServer{payload: payload})
	defer good.Close()

	m, _ := NewManager()
	outDir := tmpDir(t)
	sources := []Source{
		{URL: bad.URL + "/f.bin", Label: "坏源", Kind: "url"},
		{URL: good.URL + "/f.bin", Label: "好源", Kind: "url"},
	}
	id, err := m.StartMultiTask("h.bin", sources, outDir, 2)
	if err != nil {
		t.Fatalf("StartMultiTask: %v", err)
	}
	st := waitTask(t, m, id, 60*time.Second)
	if st.Status != "done" {
		t.Fatalf("状态 = %q err=%q, 期望 done (坏源应被跳过)", st.Status, st.Error)
	}
	if len(st.Health) != 2 {
		t.Fatalf("health 应有 2 项, got %+v", st.Health)
	}
	var badHealth *SourceHealthView
	for i := range st.Health {
		if st.Health[i].Label == "坏源" {
			badHealth = &st.Health[i]
		}
	}
	if badHealth == nil {
		t.Fatalf("health 里找不到坏源: %+v", st.Health)
	}
	if badHealth.Fails == 0 {
		t.Fatalf("坏源的失败次数应为 > 0: %+v", badHealth)
	}
}
