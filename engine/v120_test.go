package engine

// v120_test.go — v0.12.0 回归测试: 主要功能包逐条钉住。
//
//  1. 下载历史: 完成→登记 (含耗时/大小), SHA 回填, 删除/清空, 500 上限
//  2. 文件冲突: auto-rename 改名序列 / overwrite 覆盖
//  3. ProbeURL: Content-Disposition 文件名 + URL 回退
//  4. ActiveCount: 下载中计数, 暂停归零

import (
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// cdServer: 带文件名解析测试需要的探测服务器 (支持 Range + Content-Disposition)。
type cdServer struct {
	payload []byte
	cdName  string // Content-Disposition filename (空 = 不带)
	delay   time.Duration // 真实抓取每请求延迟 (0 = 不拖; 探测请求恒不拖)
}

func (s *cdServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	total := int64(len(s.payload))
	start, end := int64(0), total-1
	rng := r.Header.Get("Range")
	if strings.HasPrefix(rng, "bytes=") {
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
	isProbe := r.Method == "HEAD" || (start == 0 && end == 0)
	if !isProbe && s.delay > 0 {
		time.Sleep(s.delay)
	}
	if s.cdName != "" {
		w.Header().Set("Content-Disposition", `attachment; filename="`+s.cdName+`"`)
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(s.payload[start : end+1])
}

func parseI64(s string) (int64, error) {
	var v int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("bad")
		}
		v = v*10 + int64(c-'0')
	}
	return v, nil
}

// (下载历史功能已删除, v0.14.2)



// --- 2. 文件冲突 ---------------------------------------------------------------

func TestV120_ConflictPolicies(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 512<<10)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&cdServer{payload: payload})
	defer srv.Close()

	m, _ := NewManager()
	outDir := tmpDir(t)
	id1, err := m.StartURL(srv.URL+"/a.bin", outDir, 2)
	if err != nil {
		t.Fatal(err)
	}
	waitTask(t, m, id1, 30*time.Second)

	// auto-rename (默认): 再下同 URL → "a (1).bin"
	id2, err := m.StartURL(srv.URL+"/a.bin", outDir, 2)
	if err != nil {
		t.Fatalf("重名默认应自动改名, 却报错: %v", err)
	}
	st2 := waitTask(t, m, id2, 30*time.Second)
	if st2.Status != "done" {
		t.Fatalf("改名任务状态 = %q err=%q", st2.Status, st2.Error)
	}
	if !strings.Contains(st2.Path, "a (1).bin") {
		t.Fatalf("未改名: %q", st2.Path)
	}
	if _, err := os.Stat(filepath.Join(outDir, "a.bin")); err != nil {
		t.Fatal("原文件不见了 (不应被覆盖)")
	}

	// overwrite: StartURLAs 显式覆盖 → 原名重下
	id3, err := m.StartURLAs(srv.URL+"/a.bin", "", outDir, 2, "overwrite")
	if err != nil {
		t.Fatal(err)
	}
	st3 := waitTask(t, m, id3, 30*time.Second)
	if st3.Status != "done" || !strings.HasSuffix(st3.Path, "a.bin") {
		t.Fatalf("overwrite 未保持原名: status=%q path=%q", st3.Status, st3.Path)
	}
}

// --- 3. ProbeURL ---------------------------------------------------------------

func TestV120_ProbeURLName(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 1<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&cdServer{payload: payload, cdName: "真实名字.zip"})
	defer srv.Close()

	m, _ := NewManager()
	p, err := m.ProbeURL(srv.URL + "/whatever")
	if err != nil {
		t.Fatalf("ProbeURL: %v", err)
	}
	if p.Name != "真实名字.zip" {
		t.Fatalf("Content-Disposition 文件名未生效: %q", p.Name)
	}
	if p.Size != int64(len(payload)) || !p.RangeOK {
		t.Fatalf("探测字段不符: %+v", p)
	}
	// 无 CD 头 → 回退 URL 文件名
	srv2 := httptest.NewServer(&cdServer{payload: payload})
	defer srv2.Close()
	p2, err := m.ProbeURL(srv2.URL + "/fallback-name.bin")
	if err != nil {
		t.Fatal(err)
	}
	if p2.Name != "fallback-name.bin" {
		t.Fatalf("URL 回退名不对: %q", p2.Name)
	}
}

// --- 4. ActiveCount ------------------------------------------------------------

func TestV120_ActiveCount(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 2<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	slow := &cdServer{payload: payload}
	srv := httptest.NewServer(slow)
	defer srv.Close()

	m, _ := NewManager()
	outDir := tmpDir(t)
	id, err := m.StartURL(srv.URL+"/s.bin", outDir, 1)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if m.ActiveCount() >= 1 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if n := m.ActiveCount(); n != 1 {
		t.Fatalf("下载中 ActiveCount=%d, 期望 1", n)
	}
	m.Pause(id)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if m.ActiveCount() == 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if n := m.ActiveCount(); n != 0 {
		t.Fatalf("暂停后 ActiveCount=%d, 期望 0", n)
	}
}
