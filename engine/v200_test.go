package engine

// v200_test.go — v0.20.0 回归: 下载历史 + 站点认证请求头 + 定时下载。

import (
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestV200_History: 完成即归档 (字段正确) → 重启恢复 → 单删 → 清空。
func TestV200_History(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 2<<20)
	rand.Read(payload)
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()

	m1, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m1.StartURL(srv.URL+"/movie.bin", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, m1, id, "done")

	hist := m1.History()
	if len(hist) != 1 {
		t.Fatalf("应 1 条历史, got %d", len(hist))
	}
	e := hist[0]
	if e.Name != "movie.bin" || e.Size != int64(len(payload)) || e.Path == "" {
		t.Fatalf("字段不符: %+v", e)
	}
	if e.Proto != "直链下载" || e.ElapsedSec < 1 || e.FinishedAt.IsZero() {
		t.Fatalf("proto/耗时/时间不符: %+v", e)
	}
	if e.SHA256 == "" {
		t.Fatal("完成后指纹应已入账 (startHashing 在 recordHistory 之前?)")
	}

	// 重启恢复 (同一配置目录)
	m2, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if len(m2.History()) != 1 {
		t.Fatalf("重启后历史应恢复, got %d", len(m2.History()))
	}
	// 单删 + 清空
	m2.RemoveHistory(e.ID)
	if len(m2.History()) != 0 {
		t.Fatalf("单删后应空, got %d", len(m2.History()))
	}
	m2.ClearHistory() // 幂等, 不炸即可
}

// TestV200_Headers: 自定义请求头贯通探测与分段抓取 (Referer/UA 上服务端可见)。
func TestV200_Headers(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 1<<20)
	rand.Read(payload)

	var seenRef, seenUA atomic64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Referer") == "https://ref.example.com/page" {
			seenRef.inc()
		}
		if strings.HasPrefix(r.Header.Get("User-Agent"), "MyCustomAgent/1.0") {
			seenUA.inc()
		}
		// 探测 (HEAD) 不带这些头也别 500 —— 探测头同样带上, 这里只做记录
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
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
	headers := "Referer: https://ref.example.com/page\nUser-Agent: MyCustomAgent/1.0 (test)\n# 注释行\n坏行没有冒号\nCookie: sid=xyz"
	id, err := m.StartURLAsAdvanced(srv.URL+"/f.bin", "", "", 2, "", headers, "")
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, m, id, "done")
	if seenRef.get() == 0 || seenUA.get() == 0 {
		t.Fatalf("自定义头应到达服务端: referer=%v ua=%v", seenRef.get(), seenUA.get())
	}
}

// TestV200_Scheduled: 未来 500ms 定时 → scheduled 态 + TaskView.StartAt →
// 到点自动开始 → done; 手动「继续」= 立即开始 (不等到点)。
func TestV200_Scheduled(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 2<<20)
	rand.Read(payload)
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(65 * time.Second).Format("2006-01-02 15:04") // 跨分钟, 保证稳定未来
	id, err := m.StartURLAsAdvanced(srv.URL+"/f.bin", "", "", 2, "", "", at)
	if err != nil {
		t.Fatal(err)
	}
	// 轮询 scheduled (短) → done (长, 到点 = 定时时刻 + 巡回 tick)
	restore := speedup()
	defer restore()
	var sawSched bool
	var st2 TaskView
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		for _, s := range m.States() {
			if s.ID != id { continue }
			if s.Status == "scheduled" {
				sawSched = true
				if s.StartAt == "" { t.Fatal("scheduled 态应有 StartAt 显示值") }
			}
			if s.Status == "done" { st2 = s }
		}
		if st2.Status == "done" { break }
		time.Sleep(100 * time.Millisecond)
	}
	if !sawSched { t.Fatal("应先进入 scheduled 态") }
	if st2.Status != "done" { t.Fatalf("到点应自动开始并完成, got %s", st2.Status) }

	// 手动继续 = 立即开始 (不等到点)
	at2 := time.Now().Add(1 * time.Hour).Format("2006-01-02 15:04")
	id2, err := m.StartURLAsAdvanced(srv.URL+"/g.bin", "", "", 2, "", "", at2)
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, m, id2, "scheduled")
	m.Resume(id2)
	waitStatus(t, m, id2, "done")
}

// TestV200_ScheduledPast: 过去时刻 → 建任务直接报错。
func TestV200_ScheduledPast(t *testing.T) {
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
	past := time.Now().Add(-2 * time.Hour).Format("2006-01-02 15:04")
	if _, err := m.StartURLAsAdvanced(srv.URL+"/f.bin", "", "", 1, "", "", past); err == nil {
		t.Fatal("过去时刻应报错")
	}
}
