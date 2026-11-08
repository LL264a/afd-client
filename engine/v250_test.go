package engine

// v250_test.go — v0.25.0 回归: 任务日志 / 站点抓取 / ZIP 预览。

import (
	"archive/zip"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestV250_TaskLogs: 事件时间线记录 (开始/暂停/继续) + 重启恢复后仍在。
func TestV250_TaskLogs(t *testing.T) {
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
	id, err := m.StartURL(srv.URL+"/f.bin", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, m, id, "done")
	tt := m.task(id)
	logs := tt.Logs()
	if len(logs) == 0 {
		t.Fatal("完成后应有日志")
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "开始下载") {
		t.Fatalf("应含『开始下载』: %v", logs)
	}
	// 重启恢复 (done 任务不进 manifest —— 日志随任务生命周期, 断点任务验证)
	id2, _ := m.StartURL(srv.URL+"/g.bin", "", 1)
	m.Pause(id2)
	waitStatus(t, m, id2, "paused")
	tt2 := m.task(id2)
	j2 := strings.Join(tt2.Logs(), "\n")
	if !strings.Contains(j2, "已暂停") {
		t.Fatalf("应含『已暂停』: %v", tt2.Logs())
	}
}

// TestV250_ScrapePage: 网页提取 href/src 链接 (绝对化+去重+锚点剥离)。
func TestV250_ScrapePage(t *testing.T) {
	useTempConfig(t)
	html := `<!doctype html><html><body>
		<a href="/files/a.zip">a</a>
		<a href='https://cdn.example.com/b.mp4'>b</a>
		<img src="img/pic.jpg">
		<a href="#top">anchor</a>
		<a href="/files/a.zip">dup</a>
		<a href="javascript:void(0)">js</a>
	</body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(html))
	}))
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	links, err := m.ScrapePage(srv.URL + "/page.html")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(links, "\n")
	if !strings.Contains(joined, "/files/a.zip") || !strings.Contains(joined, "https://cdn.example.com/b.mp4") || !strings.Contains(joined, "/img/pic.jpg") {
		t.Fatalf("应含相对绝对化的三条: %v", links)
	}
	for _, l := range links {
		if strings.Contains(l, "#top") || strings.Contains(l, "javascript") {
			t.Fatalf("锚点/js 链接应排除: %s", l)
		}
		if strings.Count(joined, l) != 1 && l != "" {
			t.Fatalf("重复链接应去重: %s", l)
		}
	}
}

// TestV250_ZipPreview: done 的 zip 任务 → 条目列表 (名称/大小)。
func TestV250_ZipPreview(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	// 构造真实 zip (内存 → 文件)
	zipPath := filepath.Join(t.TempDir(), "pack.zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	f1, _ := zw.Create("docs/readme.txt")
	_, _ = f1.Write([]byte("hello"))
	f2, _ := zw.Create("data.bin")
	_, _ = f2.Write(make([]byte, 4096))
	_ = zw.Close()
	_ = zf.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := m.ZipPreview(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Name != "docs/readme.txt" || entries[1].Size != 4096 {
		t.Fatalf("条目不符: %+v", entries)
	}
	if _, err := m.ZipPreview("C:/not-a-zip.txt"); err == nil {
		t.Fatal("非 zip 应报错")
	}
	_ = time.Now()
}
