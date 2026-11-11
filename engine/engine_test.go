package engine

// engine_test.go — 引擎单测: 登录契约 (web-auth) + 游客直链分段下载。
//
// 面板契约 (internal/api/webauth.go):
//   POST /api/web-auth/login  {username,password}
//     200 → Set-Cookie: afd_session=<v> (7 天) + body {"ok":true,"token":"<24h 派生票>"}
//     401 → {"error":"invalid username or password"}   凭证错
//     409 → {"error":"web auth not configured"}        未配置账号
//     429 → {"error":"too many failed logins"}          失败节流
//   全部下载相关端点接受 afd_session cookie。

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// tmpDir: 自建临时目录 (不用 t.TempDir)。
//
// Windows 上杀毒软件会短暂持有刚写入的文件, 框架的 TempDir 清理会因此报
// "目录非空" 让测试随机失败 —— 自己的目录 + 忽略清理错误更稳。
func tmpDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "afd-client-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// useTempConfig: 把客户端配置指到临时文件 (含空 servers = 游客态)。
func useTempConfig(t *testing.T) string {
	t.Helper()
	p := filepath.Join(tmpDir(t), "afd-client.json")
	t.Setenv("AFD_CLIENT_CONFIG", p)
	return p
}

// useTempDownloadDir: 下载目录隔离到临时路径 —— mergeLocalOnly 会扫真实
// 下载目录, 不隔离的测试会把用户 E:\Download 里的文件合并进断言 (v0.14.1)。
func useTempDownloadDir(t *testing.T) {
	t.Helper()
	d := tmpDir(t)
	if err := os.Setenv("AFD_CLIENT_TEST_DLDIR", d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Unsetenv("AFD_CLIENT_TEST_DLDIR") })
}

// fakePanel: 假面板 — /api/web-auth/login 按脚本返回, /api/files 受 cookie 保护。
type fakePanel struct {
	loginStatus int // 200 / 401 / 409 / 429
	sawCookie   atomic.Bool
	sawAuthHdr  atomic.Bool
}

func (f *fakePanel) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/web-auth/login", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Username, Password string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch f.loginStatus {
		case 200:
			http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "sess-" + body.Username, Path: "/", HttpOnly: true})
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "user": map[string]any{"username": body.Username}, "token": "derived-token-24h"})
		case 401:
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid username or password", "code": 401})
		case 409:
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "web auth not configured", "code": 409})
		case 429:
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "too many failed logins, retry in 60s", "code": 429})
		}
	})
	mux.HandleFunc("/api/files", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
			f.sawCookie.Store(true)
		}
		if r.Header.Get("Authorization") != "" {
			f.sawAuthHdr.Store(true)
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "movie.mp4", "size": 1024, "is_dir": false, "mod_time": "11-02 10:00"}})
	})
	return mux
}

func TestLogin_SuccessCapturesSession(t *testing.T) {
	useTempConfig(t)
	fp := &fakePanel{loginStatus: 200}
	srv := httptest.NewServer(fp.handler())
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	view, err := m.Login(srv.URL, "alice", "s3cret")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if view.Mode != "cluster" {
		t.Fatalf("登录后 mode = %q, 期望 cluster", view.Mode)
	}
	if view.Base != srv.URL {
		t.Fatalf("base = %q, 期望 %q", view.Base, srv.URL)
	}
	// 会话 cookie + 24h token 都应被捕获
	m.mu.Lock()
	s := m.conf.currentServer()
	m.mu.Unlock()
	if !strings.Contains(s.Cookie, sessionCookie+"=") {
		t.Fatalf("未捕获 afd_session cookie: %q", s.Cookie)
	}
	if s.Token == "" {
		t.Fatal("未捕获 24h 派生 token")
	}
	// 后续请求应带 cookie 与 Bearer
	if _, err := m.ListFiles(); err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if !fp.sawCookie.Load() {
		t.Error("面板请求未携带 afd_session cookie")
	}
	if !fp.sawAuthHdr.Load() {
		t.Error("面板请求未携带 Bearer token 兜底")
	}
}

func TestLogin_ErrorMapping(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{401, "用户名或密码错误"},
		{409, "未配置登录账号"},
		{429, "失败次数过多"},
	}
	for _, tc := range cases {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			useTempConfig(t)
			fp := &fakePanel{loginStatus: tc.status}
			srv := httptest.NewServer(fp.handler())
			defer srv.Close()
			m, err := NewManager()
			if err != nil {
				t.Fatal(err)
			}
			_, err = m.Login(srv.URL, "alice", "wrong")
			if err == nil {
				t.Fatalf("HTTP %d 应报错", tc.status)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误文案 = %q, 期望含 %q", err.Error(), tc.want)
			}
			// 登录失败不得进入 cluster 模式
			if m.Session().Mode == "cluster" {
				t.Fatal("登录失败后不应是 cluster 模式")
			}
		})
	}
}

func TestLogout_ClearsSessionAndFallsBackToGuest(t *testing.T) {
	useTempConfig(t)
	fp := &fakePanel{loginStatus: 200}
	srv := httptest.NewServer(fp.handler())
	defer srv.Close()
	m, _ := NewManager()
	if _, err := m.Login(srv.URL, "alice", "s3cret"); err != nil {
		t.Fatal(err)
	}
	m.Logout()
	if m.Session().Mode != "empty" {
		t.Fatalf("登出后 mode = %q, 期望 empty", m.Session().Mode)
	}
	if _, err := m.ListFiles(); err == nil {
		t.Fatal("登出后 ListFiles 应报错 (未登录)")
	}
	if _, err := m.Start("movie.mp4", "", 4); err == nil {
		t.Fatal("登出后 Start 应报错 (未登录)")
	}
}

func TestUnauthorized_TriggersCallback(t *testing.T) {
	useTempConfig(t)
	fp := &fakePanel{loginStatus: 200}
	srv := httptest.NewServer(fp.handler())
	defer srv.Close()
	m, _ := NewManager()
	if _, err := m.Login(srv.URL, "alice", "s3cret"); err != nil {
		t.Fatal(err)
	}
	fired := make(chan struct{}, 1)
	m.SetOnUnauthorized(func() {
		select {
		case fired <- struct{}{}:
		default:
		}
	})
	// 让面板返回 401
	fp.loginStatus = 401
	// 直接让 /api/files 返回 401
	m.cl = NewClient()
	m.cl.setSession(Server{URL: srv.URL, Cookie: sessionCookie + "=x", Token: "t"})
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "login required", "code": 401})
	}))
	defer srv2.Close()
	m.cl.setSession(Server{URL: srv2.URL, Cookie: sessionCookie + "=x", Token: "t"})
	_, err := m.ListFiles()
	if err == nil {
		t.Fatal("401 应报错")
	}
	var he *HTTPError
	if !asHTTPError(err, &he) || he.Code != http.StatusUnauthorized {
		t.Fatalf("错误类型 = %T, 期望 HTTPError{401}", err)
	}
	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Fatal("401 未触发 OnUnauthorized 回调")
	}
}

func asHTTPError(err error, target **HTTPError) bool {
	if he, ok := err.(*HTTPError); ok {
		*target = he
		return true
	}
	return false
}

// rangeServer: 支持 Range 的静态文件服务器 (游客直链下载测试用)。
type rangeServer struct {
	payload []byte
	hits    atomic.Int64
}

func (rs *rangeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	total := int64(len(rs.payload))
	w.Header().Set("Accept-Ranges", "bytes")
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
		return
	}
	rs.hits.Add(1)
	start, end := int64(0), total-1
	if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
		spec := strings.TrimPrefix(rng, "bytes=")
		parts := strings.SplitN(spec, "-", 2)
		if v, err := strconv.ParseInt(parts[0], 10, 64); err == nil {
			start = v
		}
		if len(parts) == 2 && parts[1] != "" {
			if v, err := strconv.ParseInt(parts[1], 10, 64); err == nil {
				end = v
			}
		}
		if start >= total {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if end >= total {
			end = total - 1
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(rs.payload[start : end+1])
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
	_, _ = w.Write(rs.payload)
}

func TestStartURL_GuestSegmentedDownload(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 5<<20) // 5MB → 1 段 (8MB/段)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	rs := &rangeServer{payload: payload}
	srv := httptest.NewServer(rs)
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	// 游客模式: 未登录
	if m.Session().Mode != "empty" {
		t.Fatalf("初始 mode = %q, 期望 empty", m.Session().Mode)
	}
	outDir := tmpDir(t)
	id, err := m.StartURL(srv.URL+"/guest.bin", outDir, 4)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	// 等完成
	deadline := time.Now().Add(20 * time.Second)
	var st TaskView
	for time.Now().Before(deadline) {
		for _, tv := range m.States() {
			if tv.ID == id {
				st = tv
			}
		}
		if st.Status == "done" || st.Status == "error" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if st.Status != "done" {
		t.Fatalf("任务状态 = %q err=%q, 期望 done", st.Status, st.Error)
	}
	if st.Done != int64(len(payload)) {
		t.Fatalf("已下载 %d 字节, 期望 %d", st.Done, len(payload))
	}
	// 落盘内容 sha256 必须与源一致
	out := filepath.Join(outDir, "guest.bin")
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("读输出: %v", err)
	}
	want := sha256.Sum256(payload)
	if hex.EncodeToString(got[:]) == "" {
		t.Fatal("空输出")
	}
	gotSum := sha256.Sum256(got)
	if gotSum != want {
		t.Fatalf("输出 sha256 不一致: got=%x want=%x", gotSum, want)
	}
	// 游客任务不得带任何集群来源标签
	for _, p := range st.PerNode {
		if p.Label == "SZ" || p.Label == "HK" {
			t.Fatalf("游客任务不应出现集群来源: %+v", p)
		}
	}
}

// v0.4.0: 旧配置**不再**自动变成已登录会话 —— 只记住服务器地址供登录页
// 预填; token 丢弃。未登录动作就不该显示集群信息。
func TestConfig_LegacyNodesMigratedToServer(t *testing.T) {
	dir := tmpDir(t)
	p := filepath.Join(dir, "afd-client.json")
	legacy := `{"nodes":[{"name":"SZ","url":"https://old.example.com","token":"legacy-token"}]}`
	if err := os.WriteFile(p, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AFD_CLIENT_CONFIG", p)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	v := m.Session()
	if v.Mode != "empty" {
		t.Fatalf("旧配置迁移后 mode = %q, 期望 empty (不自动登录)", v.Mode)
	}
	if m.RememberedURL() != "https://old.example.com" {
		t.Fatalf("RememberedURL = %q, 期望记住服务器地址", m.RememberedURL())
	}
	// 旧 token 不得被采用
	m.mu.Lock()
	s := m.conf.currentServer()
	m.mu.Unlock()
	if s.Token != "" || s.Cookie != "" {
		t.Fatalf("旧 token 不得被采用为会话: %+v", s)
	}
	// 迁移应落盘一次 (磁盘上不再有 nodes 旧格式)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "legacy-token") {
		t.Fatalf("迁移后配置文件仍含旧 token: %s", string(b))
	}
}

// TestSessionRequiresCredentials: 只有地址、无任何凭据 → 游客态;
// API Key (Token) 或 web cookie 任一存在 → cluster (v0.8.3 API Key 直连)。
func TestSessionRequiresCredentials(t *testing.T) {
	useTempConfig(t)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.conf.Servers = []Server{{URL: "https://x.example.com"}}
	m.mu.Unlock()
	if m.Session().Mode != "empty" {
		t.Fatalf("仅地址无凭据应为 empty, got %q", m.Session().Mode)
	}
	m.mu.Lock()
	m.conf.Servers = []Server{{URL: "https://x.example.com", Token: "afdk_api-key"}}
	m.mu.Unlock()
	if m.Session().Mode != "cluster" {
		t.Fatalf("有 API Key 应为 cluster, got %q", m.Session().Mode)
	}
	m.mu.Lock()
	m.conf.Servers = []Server{{URL: "https://x.example.com", Cookie: "afd_session=s", Token: "t"}}
	m.mu.Unlock()
	if m.Session().Mode != "cluster" {
		t.Fatalf("有会话 cookie 应为 cluster, got %q", m.Session().Mode)
	}
}

// TestClusterNodes_RequiresLogin: 未登录时集群查询必须拒绝。
func TestClusterNodes_RequiresLogin(t *testing.T) {
	useTempConfig(t)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.ClusterNodes(); err == nil {
		t.Fatal("未登录时 ClusterNodes 应报错")
	}
}

func TestStart_RequiresLogin(t *testing.T) {
	useTempConfig(t)
	m, _ := NewManager()
	if _, err := m.Start("movie.mp4", tmpDir(t), 4); err == nil {
		t.Fatal("未登录时 Start 应报错")
	}
}

// --- v0.5.0: 多源分段下载 ---------------------------------------------------

// multiRangeServer: 支持 Range 的静态服务器 (多源测试用)。
type multiRangeServer struct {
	payload []byte
	hits    atomic.Int64
}

func (rs *multiRangeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	total := int64(len(rs.payload))
	w.Header().Set("Accept-Ranges", "bytes")
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
		return
	}
	rs.hits.Add(1)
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
		if start >= total {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if end >= total {
			end = total - 1
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(rs.payload[start : end+1])
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
	_, _ = w.Write(rs.payload)
}

// TestStartMultiTask_SplitsAcrossSources: 两个源各供约一半, 落盘 sha256
// 与源一致, 且 per_node 里两个源都有贡献 (真正的多元下载)。
func TestStartMultiTask_SplitsAcrossSources(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 6<<20) // 6MB → 1 段 (8MB/段) — 用更小的段保证多源
	payload = payload[:1<<20]
	_ = payload
	big := make([]byte, 20<<20) // 20MB → 3 段
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	rs1 := &multiRangeServer{payload: big}
	rs2 := &multiRangeServer{payload: big}
	s1 := httptest.NewServer(rs1)
	defer s1.Close()
	s2 := httptest.NewServer(rs2)
	defer s2.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	outDir := tmpDir(t)
	sources := []Source{
		{URL: s1.URL + "/f.bin", Label: "源A", Kind: "url"},
		{URL: s2.URL + "/f.bin", Label: "源B", Kind: "url"},
	}
	id, err := m.StartMultiTask("f.bin", sources, outDir, 4)
	if err != nil {
		t.Fatalf("StartMultiTask: %v", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	var st TaskView
	for time.Now().Before(deadline) {
		for _, tv := range m.States() {
			if tv.ID == id {
				st = tv
			}
		}
		if st.Status == "done" || st.Status == "error" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if st.Status != "done" {
		t.Fatalf("任务状态 = %q err=%q", st.Status, st.Error)
	}
	if st.Done != int64(len(big)) {
		t.Fatalf("已下载 %d, 期望 %d", st.Done, len(big))
	}
	// 落盘内容一致
	got, err := os.ReadFile(filepath.Join(outDir, "f.bin"))
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(big)
	if sha256.Sum256(got) != want {
		t.Fatal("落盘内容与源不一致")
	}
	// 两个源都应有贡献
	labels := map[string]int64{}
	for _, p := range st.PerNode {
		labels[p.Label] = p.Bytes
	}
	if len(labels) != 2 {
		t.Fatalf("应有两个来源有贡献, got %+v", labels)
	}
	for l, b := range labels {
		if b <= 0 {
			t.Fatalf("来源 %s 贡献 0 字节", l)
		}
	}
	if len(st.Sources) != 2 {
		t.Fatalf("Sources 应列两个源, got %v", st.Sources)
	}
}

// TestStartMultiTask_FailingSourceFallsBack: 一个源 404, 另一个正常 →
// 任务仍能完成 (单源故障自动切换)。
func TestStartMultiTask_FailingSourceFallsBack(t *testing.T) {
	useTempConfig(t)
	big := make([]byte, 12<<20)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	}))
	defer bad.Close()
	good := httptest.NewServer(&multiRangeServer{payload: big})
	defer good.Close()

	m, _ := NewManager()
	outDir := tmpDir(t)
	sources := []Source{
		{URL: bad.URL + "/f.bin", Label: "坏源", Kind: "url"},
		{URL: good.URL + "/f.bin", Label: "好源", Kind: "url"},
	}
	id, err := m.StartMultiTask("f2.bin", sources, outDir, 4)
	if err != nil {
		t.Fatalf("StartMultiTask: %v", err)
	}
	deadline := time.Now().Add(40 * time.Second)
	var st TaskView
	for time.Now().Before(deadline) {
		for _, tv := range m.States() {
			if tv.ID == id {
				st = tv
			}
		}
		if st.Status == "done" || st.Status == "error" {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if st.Status != "done" {
		t.Fatalf("坏源应被跳过, 由好源完成; 状态 = %q err=%q", st.Status, st.Error)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "f2.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(got) != sha256.Sum256(big) {
		t.Fatal("落盘内容与源不一致")
	}
}

// TestBuildMultiSourceTask_MergesSameFileAcrossServers: 两台假面板各有同名
// 文件 → 文件库合并成一条 (2 源), 点下载 → 多源任务。
func TestBuildMultiSourceTask_MergesSameFileAcrossServers(t *testing.T) {
	useTempConfig(t)
	mk := func(name string, files []map[string]any) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/web-auth/login":
				http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "sess-" + name})
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "token": "tok-" + name})
			case "/api/files":
				_ = json.NewEncoder(w).Encode(files)
			case "/api/files/download":
				// 真实 AFD 的下载端点 (Range 支持)
				body := make([]byte, 4096)
				for i := range body {
					body[i] = byte(i)
				}
				w.Header().Set("Accept-Ranges", "bytes")
				if r.Method == http.MethodHead {
					w.Header().Set("Content-Length", strconv.Itoa(len(body)))
					return
				}
				start, end := 0, len(body)-1
				if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
					parts := strings.SplitN(strings.TrimPrefix(rng, "bytes="), "-", 2)
					if v, err := strconv.Atoi(parts[0]); err == nil {
						start = v
					}
					if len(parts) == 2 && parts[1] != "" {
						if v, err := strconv.Atoi(parts[1]); err == nil {
							end = v
						}
					}
					if end >= len(body) {
						end = len(body) - 1
					}
					w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(body)))
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write(body[start : end+1])
					return
				}
				w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				_, _ = w.Write(body)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
	}
	// 两台各有共同文件 movie.mp4 与各自独有文件 (同名合并 → 多源)
	s1 := mk("srv1", []map[string]any{
		{"name": "movie.mp4", "size": 4096, "is_dir": false, "mod_time": "11-02 10:00"},
		{"name": "only-1.txt", "size": 10, "is_dir": false, "mod_time": "11-02 10:00"},
	})
	defer s1.Close()
	s2 := mk("srv2", []map[string]any{
		{"name": "movie.mp4", "size": 4096, "is_dir": false, "mod_time": "11-02 10:00"},
		{"name": "only-2.txt", "size": 20, "is_dir": false, "mod_time": "11-02 10:00"},
	})
	defer s2.Close()

	m, _ := NewManager()
	if _, err := m.Login(s1.URL, "u", "p"); err != nil {
		t.Fatalf("Login1: %v", err)
	}
	if _, err := m.Login(s2.URL, "u", "p"); err != nil {
		t.Fatalf("Login2: %v", err)
	}
	if n := len(m.Session().Servers); n != 2 {
		t.Fatalf("应有 2 台服务器, got %d", n)
	}
	lib, err := m.FileLibrary("")
	if err != nil {
		t.Fatalf("FileLibrary: %v", err)
	}
	byName := map[string]LibraryEntry{}
	for _, e := range lib.Entries {
		byName[e.Name] = e
	}
	mv, ok := byName["movie.mp4"]
	if !ok {
		t.Fatal("文件库应含 movie.mp4")
	}
	if len(mv.Sources) != 2 {
		t.Fatalf("同名文件应合并为 2 源, got %+v", mv.Sources)
	}
	if o, ok := byName["only-1.txt"]; !ok || len(o.Sources) != 1 {
		t.Fatalf("只在一台的文件应为 1 源, got %+v", o)
	}
	if o, ok := byName["only-2.txt"]; !ok || len(o.Sources) != 1 {
		t.Fatalf("只在一台的文件应为 1 源, got %+v", o)
	}
	// 构建多源任务
	outDir := tmpDir(t)
	if _, err := m.BuildMultiSourceTask("movie.mp4", outDir, 4); err != nil {
		t.Fatalf("BuildMultiSourceTask: %v", err)
	}
}

// taskChunks: 测试用 —— 段表经 TaskDetail 取 (v0.35.0 拆出 States)。
func taskChunks(m *Manager, id string) []ChunkView { return m.TaskDetail(id).Chunks }
