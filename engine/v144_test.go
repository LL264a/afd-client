package engine

// v144_test.go — v0.14.4 回归: 本地文件删除 (路径安全校验) + 服务器文件删除。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestV144_DeleteLocalFile(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	m, _ := NewManager()
	dlDir := m.DownloadDir()

	// 合法: 下载目录内的文件
	f := filepath.Join(dlDir, "del-me.bin")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f+stateSuffix, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteLocalFile(f); err != nil {
		t.Fatalf("DeleteLocalFile: %v", err)
	}
	if _, err := os.Stat(f); !os.IsNotExist(err) {
		t.Fatal("文件未删除")
	}
	if _, err := os.Stat(f + stateSuffix); !os.IsNotExist(err) {
		t.Fatal("断点状态未一并删除")
	}

	// 越界: 下载目录外的路径必须拒绝
	outside := filepath.Join(filepath.Dir(dlDir), "outside.bin")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(outside)
	if err := m.DeleteLocalFile(outside); err == nil {
		t.Fatal("下载目录外的路径应被拒绝")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("越界文件竟被删除")
	}
	// 下载根自身不可删
	if err := m.DeleteLocalFile(dlDir); err == nil {
		t.Fatal("下载根自身应被拒绝")
	}
	// 空路径
	if err := m.DeleteLocalFile(""); err == nil {
		t.Fatal("空路径应被拒绝")
	}
}

func TestV144_DeleteServerFile(t *testing.T) {
	useTempConfig(t)
	var delCalls atomic.Int64
	var lastPath atomic.Value
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/web-auth/login":
			http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "s"})
			_, _ = w.Write([]byte(`{"ok":true,"token":"t"}`))
		case "/api/files/delete":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			delCalls.Add(1)
			var req struct {
				Path string `json:"path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			lastPath.Store(req.Path)
			_, _ = w.Write([]byte(`{"ok":true,"deleted":"` + req.Path + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer panel.Close()

	m, _ := NewManager()
	if _, err := m.Login(panel.URL, "u", "p"); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteServerFile("movie.mp4"); err != nil {
		t.Fatalf("DeleteServerFile: %v", err)
	}
	if delCalls.Load() != 1 {
		t.Fatalf("delete 调用 %d 次, 期望 1", delCalls.Load())
	}
	if p, _ := lastPath.Load().(string); p != "movie.mp4" {
		t.Fatalf("path = %q, 期望 movie.mp4", p)
	}
	// 未登录 → 报错 (独立配置: 不吃前序登录态)
	useTempConfig(t)
	m2, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m2.DeleteServerFile("x"); err == nil {
		t.Fatal("未登录应报错")
	}
}
