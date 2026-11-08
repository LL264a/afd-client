package engine

// v230_test.go — v0.23.0 回归: 多队列 / 站点认证库 / 分类归档 / 重试可配 /
// 任务导入导出。

import (
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestV230_Queues: 队列并发隔离 —— main 满时 q2 的任务照跑; 删队列任务回 main。
func TestV230_Queues(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	restore := speedup()
	defer restore()
	payload := make([]byte, 16<<20)
	rand.Read(payload)
	srv := httptest.NewServer(&slowRangeServer{payload: payload, delay: 150 * time.Millisecond})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetQueueLimit("main", 1); err != nil {
		t.Fatal(err)
	}
	if err := m.AddQueue("q2", 0); err != nil {
		t.Fatal(err)
	}
	id1, _ := m.StartURLAsAdvanced(srv.URL+"/a.bin", "", "", 1, "", "", "")
	waitStatus(t, m, id1, "down")
	id2, _ := m.StartURLAsAdvanced(srv.URL+"/b.bin", "", "", 1, "", "", "")
	m.SetTaskQueue(id2, "q2")
	id3, _ := m.StartURLAsAdvanced(srv.URL+"/c.bin", "", "", 1, "", "", "")
	m.SetTaskQueue(id3, "q2")
	deadline := time.Now().Add(8 * time.Second)
	seen := 0
	for time.Now().Before(deadline) {
		seen = 0
		for _, st := range m.States() {
			if (st.ID == id2 || st.ID == id3) && st.Status == "down" {
				seen++
			}
		}
		if seen == 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if seen != 2 {
		t.Fatalf("q2 两个任务都应在跑 (main 满不堵 q2), down=%d", seen)
	}
	m.RemoveQueue("q2")
	if tt := m.task(id2); tt.queueName() != "main" {
		t.Fatalf("删除队列后任务应回 main, got %s", tt.queueName())
	}
	m.PauseAll()
}

// TestV230_SiteAuths: 库按 host 自动带请求头; 任务显式 headers 并存生效。
func TestV230_SiteAuths(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 1<<20)
	rand.Read(payload)
	var gotLib, gotTask atomic64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Lib") == "yes" {
			gotLib.inc()
		}
		if r.Header.Get("X-Task") == "win" {
			gotTask.inc()
		}
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", itoa(len(payload)))
		if r.Method == http.MethodHead {
			return
		}
		http.ServeContent(w, r, "f.bin", time.Now(), strings.NewReader(string(payload)))
	}))
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	host := sourceHostOf(srv.URL)
	if err := m.SetSiteAuth(host, "X-Lib: yes"); err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURLAsAdvanced(srv.URL+"/f.bin", "", "", 1, "", "X-Task: win", "")
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, m, id, "done")
	if gotLib.get() == 0 {
		t.Fatal("站点库请求头应自动带上")
	}
	if gotTask.get() == 0 {
		t.Fatal("任务显式请求头应生效")
	}
	if err := m.RemoveSiteAuth(host); err != nil {
		t.Fatal(err)
	}
	if len(m.SiteAuths()) != 0 {
		t.Fatal("删除后应为空")
	}
}

// TestV230_Category: 开启 + 默认目录 → 按扩展名归类; 无匹配落根; 重启恢复。
func TestV230_Category(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 1<<20)
	rand.Read(payload)
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	dl := m.DownloadDir()
	if err := m.SetAutoCategory(true); err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURLAsAdvanced(srv.URL+"/movie.mp4", "", "", 1, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, m, id, "done")
	if !strings.Contains(filepath.ToSlash(st.Path), filepath.ToSlash(filepath.Join(dl, "视频"))) {
		t.Fatalf("mp4 应归档到 视频/, got %s", st.Path)
	}
	id2, err := m.StartURLAsAdvanced(srv.URL+"/data.xyz", "", "", 1, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	st2 := waitStatus(t, m, id2, "done")
	if filepath.Dir(st2.Path) != dl {
		t.Fatalf("无匹配扩展名应落下载根, got %s", st2.Path)
	}
	// 持久化: 重启后开关仍在
	m2, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if m2.categoryFor("y.mp4") != "视频" {
		t.Fatalf("重启后分类开关应恢复 (mp4 → 视频), got %q", m2.categoryFor("y.mp4"))
	}
}

// TestV230_RetryMax: 0 = 关 (失败不排程); 重新打开后失败重新排程。
func TestV230_RetryMax(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	restore := speedup()
	defer restore()
	fs := &flakyServer{payload: []byte("never arrives")}
	fs.broken.Store(true)
	srv := httptest.NewServer(fs)
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetAutoRetryMax(0); err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURLAsAdvanced(srv.URL+"/f.bin", "", "", 1, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, m, id, "error")
	time.Sleep(300 * time.Millisecond)
	if st.RetryIn != 0 {
		t.Fatalf("重试关掉后失败不应排程, retry_in=%d", st.RetryIn)
	}
	if err := m.SetAutoRetryMax(2); err != nil {
		t.Fatal(err)
	}
	m.Resume(id)
	// 轮询窗口内见过任意一次 retry_in>0 即可 (耗尽前的多次 error 状态并存,
	// 采样可能恰落在最终耗尽的 error 上)
	deadline2 := time.Now().Add(5 * time.Second)
	sawSched := false
	for time.Now().Before(deadline2) {
		for _, s := range m.States() {
			if s.ID == id && s.Status == "error" && s.RetryIn > 0 {
				sawSched = true
			}
		}
		if sawSched {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !sawSched {
		t.Fatal("重试开后失败应重新排程 (窗口内未见 retry_in>0)")
	}
}

// TestV230_ImportExport: 导出 → 清空 → 导入恢复 (同 ID 重复导入跳过)。
func TestV230_ImportExport(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 1<<20)
	rand.Read(payload)
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(srv.URL+"/exp.bin", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	m.Pause(id)
	waitStatus(t, m, id, "paused")
	expPath := filepath.Join(t.TempDir(), "export.json")
	if err := m.ExportTasksTo(expPath); err != nil {
		t.Fatalf("导出: %v", err)
	}
	m.manifestMu.Lock()
	_ = os.WriteFile(m.manifestPath, []byte("[]"), 0o600)
	m.manifestMu.Unlock()
	m2, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if len(m2.States()) != 0 {
		t.Fatal("清空后应无任务")
	}
	n, err := m2.ImportTasksFrom(expPath)
	if err != nil || n != 1 {
		t.Fatalf("导入应 1 条: n=%d err=%v", n, err)
	}
	if tt := m2.task(id); tt == nil {
		t.Fatal("导入后任务应恢复")
	}
	n2, _ := m2.ImportTasksFrom(expPath)
	if n2 != 0 {
		t.Fatalf("同 ID 重复导入应跳过, got %d", n2)
	}
}
