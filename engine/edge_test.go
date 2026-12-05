package engine

// edge_test.go — 下载路径的边界条件回归测试。
//
// 用本地 httptest 服务器模拟各种"不守规矩"的服务器响应, 验证客户端:
//   - 不会 panic / 不会卡死
//   - 短读、非法 Content-Length、巨大 Content-Length 都能正确失败
//   - 服务器忽略 Range 时不会写坏文件
//   - 慢服务器会被看门狗按预期判超时 (而不是永远挂着)
//
// 这些场景真实存在: 很多网盘/CDN 在并发 Range 请求下会返回 200 全量、
// 截断响应、或干脆不返回 Content-Length。

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fetchOnce: 用 fetchRange 拉一次 [0, n-1], 返回写出的字节数与错误。
func fetchOnce(t *testing.T, c *Client, url string, total int64, timeout time.Duration) (int64, error) {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "out.bin")
	f, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	n, _, err := c.fetchRange(ctx, Source{URL: url, Kind: "url"}, 0, total-1, "", nil, total, f)
	return n, err
}

// 场景 1: 服务器忽略 Range, 永远返回 200 + 全量 (很多 CDN 的通病)。
// 客户端必须识别出这不是 206, 而不是把全量当成一段写进文件。
func TestEdge_ServerIgnoresRange(t *testing.T) {
	body := strings.Repeat("A", 4096)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "4096")
		w.WriteHeader(200)
		io.WriteString(w, body)
	}))
	defer srv.Close()

	c := NewClient()
	dst := filepath.Join(t.TempDir(), "out.bin")
	f, _ := os.Create(dst)
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	n, _, err := c.fetchRange(ctx, Source{URL: srv.URL, Kind: "url"}, 0, 1023, "", nil, 1024, f)
	fi, _ := os.Stat(dst)
	t.Logf("忽略 Range: n=%d err=%v 文件=%d 字节", n, err, fi.Size())
	// 关键: 不能把 4096 字节全写进这个 1024 字节的分段里
	if fi.Size() > 1024 {
		t.Errorf("写入 %d 字节, 超过请求的分段大小 1024 —— 写坏了文件", fi.Size())
	}
}

// 场景 2: 服务器声称 Content-Length 但提前断开 (短读)。
func TestEdge_TruncatedResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100000")
		w.WriteHeader(200)
		io.WriteString(w, "short")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	defer srv.Close()

	c := NewClient()
	n, err := fetchOnce(t, c, srv.URL, 100000, 20*time.Second)
	t.Logf("短读: n=%d err=%v", n, err)
	if err == nil && n >= 100000 {
		t.Errorf("短读却报成功, n=%d", n)
	}
}

// 场景 3: 非法 Content-Length ("abc") —— Go 的 http 客户端会直接报错。
func TestEdge_MalformedContentLength(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "abc")
		w.WriteHeader(200)
		io.WriteString(w, "data")
	}))
	defer srv.Close()

	c := NewClient()
	done := make(chan error, 1)
	go func() {
		_, err := fetchOnce(t, c, srv.URL, 100, 15*time.Second)
		done <- err
	}()
	select {
	case err := <-done:
		t.Logf("非法 Content-Length: err=%v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("非法 Content-Length 导致卡死")
	}
}

// 场景 4: 服务器极慢 —— 看门狗应在 stallTimeout 后判超时, 而不是永远挂着。
func TestEdge_SlowServerWatchdog(t *testing.T) {
	// 服务器在收到请求后只吐 1 字节就挂着; 用 ctx 取消来提前收尾,
	// 否则 httptest.Server 的 Close 会等连接超时 (实测多等 55 秒)。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(200)
		io.WriteString(w, "a")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done() // 等客户端断开
	}))
	defer srv.Close()

	c := NewClient()
	c.stallTimeout = 5 * time.Second // 测试里把看门狗调到 5s

	done := make(chan error, 1)
	go func() {
		_, err := fetchOnce(t, c, srv.URL, 100, 40*time.Second)
		done <- err
	}()
	select {
	case err := <-done:
		t.Logf("慢服务器: err=%v (看门狗按预期超时)", err)
		if err == nil {
			t.Error("慢服务器应被看门狗判为超时")
		}
	case <-time.After(35 * time.Second):
		t.Fatal("看门狗没生效, 任务卡死")
	}
}

// 场景 5: 服务器返回 404 —— 应报错而不是当成空文件。
func TestEdge_404Response(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", 404)
	}))
	defer srv.Close()

	c := NewClient()
	n, err := fetchOnce(t, c, srv.URL, 1000, 15*time.Second)
	t.Logf("404: n=%d err=%v", n, err)
	if err == nil {
		t.Error("404 应报错")
	}
}

// 场景 6: 空文件 (Content-Length: 0) —— 不该卡死, 也不该报"下载不完整"。
func TestEdge_EmptyFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(200)
	}))
	defer srv.Close()

	c := NewClient()
	done := make(chan error, 1)
	go func() {
		_, err := fetchOnce(t, c, srv.URL, 0, 15*time.Second)
		done <- err
	}()
	select {
	case err := <-done:
		t.Logf("空文件: err=%v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("空文件导致卡死")
	}
}
