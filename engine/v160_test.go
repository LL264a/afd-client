package engine

// v160_test.go — v0.16.0 回归: 卡死看门狗 + SHA-256 预期指纹闭环。
//
//  1. stall 看门狗: 服务器吐几个字节后僵死 → fetchRange 在阈值附近报短读
//     (旧版要挂满 chunkTimeout 15 分钟), 错误归类为可拆段的传输中断。
//  2. 指纹闭环: 面板 /api/files/sha256 (v3.19.78) → startMulti 静默拉取
//     expectSHA256 → 下载完成自动比对 → Verify = ok / mismatch。
//     面板无此端点 (404) → 静默跳过, Verify 为空, 下载照常完成。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// TestV160_StallWatchdog: 吐 4 字节后永久挂起 → 看门狗在 stallTimeout 附近
// 解除阻塞, 错误归入短读 (可拆段重试)。
func TestV160_StallWatchdog(t *testing.T) {
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-9/10")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("ABCD"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// 客户端断开 (看门狗 cancel) 后 handler 才退出 —— 否则
		// httptest.Server.Close 会等这个僵死 handler 到天荒地老。
		<-r.Context().Done()
	}))
	defer hs.Close()

	cl := NewClient()
	cl.stallTimeout = 300 * time.Millisecond
	src := Source{URL: hs.URL + "/f.bin", Kind: "url"}

	start := time.Now()
	// v0.32.0: 流式签名 — 计数写入器验证部分进度 (僵死前吐出的 4 字节)
	n, _, err := cl.fetchRange(context.Background(), src, 0, 9, "", nil, 0, io.Discard)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("僵死连接应报错")
	}
	if n != 4 {
		t.Fatalf("部分进度应保留 4 字节, got %d", n)
	}
	// 巡检间隔 2s + 阈值 300ms → 上限放宽到 4s; 但绝不该接近 15 分钟。
	if elapsed > 4*time.Second {
		t.Fatalf("看门狗未及时解除阻塞: %v", elapsed)
	}
	if !isTransferError(err) {
		t.Fatalf("stall 错误应归类传输中断 (走拆段/换源), got %v", err)
	}
}

// TestV160_StreamWatchdog: 单流路径同样受看门狗保护。
func TestV160_StreamWatchdog(t *testing.T) {
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("partial"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer hs.Close()

	cl := NewClient()
	cl.stallTimeout = 300 * time.Millisecond
	src := Source{URL: hs.URL + "/f.bin", Kind: "url"}

	start := time.Now()
	_, _, err := cl.streamSource(context.Background(), src, io.Discard, nil, "", nil)
	if err == nil {
		t.Fatal("僵死连接应报错")
	}
	if el := time.Since(start); el > 4*time.Second {
		t.Fatalf("看门狗未及时解除阻塞: %v", el)
	}
}

// v160 面板 fake: 登录 + 下载 (ServeFile 自带 206/HEAD) + 指纹端点。
type v160Panel struct {
	t        *testing.T
	dlDir    string
	shaResp  atomic.Value // string: 指纹端点返回的 sha256 ("404" = 模拟旧面板)
	shaCalls atomic.Int64
}

func (p *v160Panel) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/web-auth/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "s"})
		_, _ = w.Write([]byte(`{"ok":true,"token":"t"}`))
	})
	mux.HandleFunc("/api/files", func(w http.ResponseWriter, r *http.Request) {
		// 列表: sourcesForFile 先列目录找同名文件 (裸数组形态)。
		fi, err := os.Stat(filepath.Join(p.dlDir, "f.bin"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]FileEntry{
			{Name: "f.bin", Size: fi.Size(), IsDir: false, ModTime: fi.ModTime().Format(time.RFC3339)},
		})
	})
	mux.HandleFunc("/api/files/download", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(p.dlDir, r.URL.Query().Get("name")))
	})
	mux.HandleFunc("/api/files/sha256", func(w http.ResponseWriter, r *http.Request) {
		p.shaCalls.Add(1)
		v, _ := p.shaResp.Load().(string)
		if v == "404" || v == "" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"sha256": v, "size": 1, "cached": false})
	})
	return mux
}

// waitTaskVerify: 轮询任务终态 (done + 哈希完成) 并返回 Verify 字段。
func waitTaskVerify(t *testing.T, m *Manager, id string) string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		// v0.25.4: 等哈希状态真正落定 (hashState "" → hashing → done),
		// 旧判据 !Hashing 会把"还没开始算"误当成"算完了"。
		if tk := m.task(id); tk != nil && tk.finished.Load() {
			tk.mu.Lock()
			hs := tk.hashState
			tk.mu.Unlock()
			if hs == "done" {
				for _, st := range m.States() {
					if st.ID == id {
						return st.Verify
					}
				}
			}
		}
		time.Sleep(60 * time.Millisecond)
	}
	t.Fatal("任务 15s 内未完成+哈希")
	return ""
}

// TestV160_ExpectSHA_VerifyOK: 指纹端点返回正确指纹 → Verify=ok。
func TestV160_ExpectSHA_VerifyOK(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	content := []byte("v0.16.0 fingerprint roundtrip payload")
	sum := sha256.Sum256(content)

	p := &v160Panel{t: t}
	p.dlDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(p.dlDir, "f.bin"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	p.shaResp.Store(hex.EncodeToString(sum[:]))
	panel := httptest.NewServer(p.handler())
	defer panel.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Login(panel.URL, "u", "p"); err != nil {
		t.Fatal(err)
	}
	srcs, err := m.sourcesForFile("f.bin")
	if err != nil {
		t.Fatalf("sourcesForFile: %v", err)
	}
	if len(srcs) == 0 || srcs[0].Kind != "afd" {
		t.Fatalf("应得到 afd 源, got %+v", srcs)
	}
	id, err := m.startMulti("f.bin", "f.bin", srcs, "", 2, "", nil, time.Time{})
	if err != nil {
		t.Fatalf("startMulti: %v", err)
	}
	if got := waitTaskVerify(t, m, id); got != "ok" {
		t.Fatalf("Verify = %q, 期望 ok", got)
	}
	if p.shaCalls.Load() == 0 {
		t.Fatal("指纹端点未被调用")
	}
}

// TestV160_ExpectSHA_Mismatch: 错误指纹 → Verify=mismatch。
func TestV160_ExpectSHA_Mismatch(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	content := []byte("content whose real hash differs from the expectation")

	p := &v160Panel{t: t}
	p.dlDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(p.dlDir, "f.bin"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	p.shaResp.Store(fmt.Sprintf("%064x", 0xdeadbeef))
	panel := httptest.NewServer(p.handler())
	defer panel.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Login(panel.URL, "u", "p"); err != nil {
		t.Fatal(err)
	}
	srcs, err := m.sourcesForFile("f.bin")
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.startMulti("f.bin", "f.bin", srcs, "", 2, "", nil, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got := waitTaskVerify(t, m, id); got != "mismatch" {
		t.Fatalf("Verify = %q, 期望 mismatch", got)
	}
}

// TestV160_ExpectSHA_NoEndpoint: 旧面板 (404) → 静默跳过, 下载照常完成,
// Verify 为空。
func TestV160_ExpectSHA_NoEndpoint(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	content := []byte("legacy panel without sha256 endpoint")

	p := &v160Panel{t: t}
	p.dlDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(p.dlDir, "f.bin"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	p.shaResp.Store("404")
	panel := httptest.NewServer(p.handler())
	defer panel.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Login(panel.URL, "u", "p"); err != nil {
		t.Fatal(err)
	}
	srcs, err := m.sourcesForFile("f.bin")
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.startMulti("f.bin", "f.bin", srcs, "", 2, "", nil, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got := waitTaskVerify(t, m, id); got != "" {
		t.Fatalf("旧面板 Verify 应为空 (跳过比对), got %q", got)
	}
}
