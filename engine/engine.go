// Package engine: AFD 客户端下载引擎。
//
// 两种运行模式:
//
//	guest   未添加服务器 — 普通下载器: 粘贴任意 HTTP(S) 直链, 多线程
//	        分段下载, 界面/引擎零集群信息。
//	cluster 已登录某台 AFD 服务器 (面板账号密码 → web-auth 会话) —
//	        解锁该服务器的文件库与多源调度下载: 每段走服务器 302 调度,
//	        由服务器把连接分摊到它的集群节点; 客户端只跟随重定向,
//	        不直接与集群其它节点通信。
//
// 会话: POST /api/web-auth/login (账号密码) → 7 天 afd_session cookie +
// 24h 派生 token; 全部面板请求携带 cookie(+token 兜底); 任一 401 →
// 会话过期, OnUnauthorized 回调通知 UI 弹回登录页。
package engine

import (

	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	ChunkSize     = int64(8 << 20) // 8MB/段
	MaxChunkRetry = 6
	stateSuffix   = ".afdstate.json"
	sessionCookie = "afd_session"
)

// Server: 已登录的 AFD 服务器 (会话)。
type Server struct {
	URL    string `json:"url"`    // 面板 base, 如 https://afd.ll264a.xin
	User   string `json:"user"`   // 登录账号
	Cookie string `json:"cookie"` // afd_session=<value> (7 天)
	Token  string `json:"token"`  // 24h 派生 Bearer (兜底)
}

// Config: 客户端持久化配置。
type Config struct {
	Servers []Server `json:"servers,omitempty"` // 已登录的服务器 (v1: 只用第一个)
	// RememberedURL 只是"记住上次用的服务器地址", 供登录页预填。
	// **不构成凭据**: 旧配置里的 auth_token 不再自动当会话用 ——
	// 客户端未做任何登录动作就不该显示集群信息 (v0.4.0)。
	RememberedURL string `json:"remembered_url,omitempty"`
}

// ConfigPath: 配置文件路径 (%USERPROFILE%\.afd-client.json)。
func ConfigPath() string {
	if p := os.Getenv("AFD_CLIENT_CONFIG"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".afd-client.json"
	}
	return filepath.Join(home, ".afd-client.json")
}

// LoadConfig 读配置。
//
// v0.4.0: 旧格式 {nodes:[{url,token}]} **不再迁移成已登录会话** ——
// 只记住服务器地址 (RememberedURL, 登录页预填), token 丢弃。旧版静默
// 迁移导致"打开客户端就显示集群节点", 与"不登录 = 普通下载器"的原则冲突。
func LoadConfig() (*Config, error) {
	p := ConfigPath()
	b, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return &Config{}, nil
		}
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err == nil && (len(c.Servers) > 0 || c.RememberedURL != "") {
		return &c, nil
	}
	// 旧格式: 只取地址, 不取 token
	var legacy struct {
		Nodes []struct {
			URL   string `json:"url"`
			Token string `json:"token"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(b, &legacy); err == nil && len(legacy.Nodes) > 0 {
		c := &Config{RememberedURL: strings.TrimRight(legacy.Nodes[0].URL, "/")}
		// 落盘一次, 避免每次启动重复迁移 (旧 token 就此丢弃)
		_ = c.save()
		return c, nil
	}
	return &Config{}, nil
}

func (c *Config) save() error {
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(ConfigPath(), b, 0o600)
}

// FileEntry: 服务器文件条目。
type FileEntry struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	IsDir   bool   `json:"is_dir"`
	ModTime string `json:"mod_time"`
}

// NodeView: 服务器自报的集群成员 (登录态节点页)。
type NodeView struct {
	Name    string `json:"name"`
	Addr    string `json:"addr"`
	Status  string `json:"status"`
	ID      string `json:"id"`
	IsLocal bool   `json:"is_local"`
}

// ChunkView: 分块状态 (分块网格; By = 供流来源)。
type ChunkView struct {
	Start int64  `json:"start"`
	End   int64  `json:"end"`
	Done  bool   `json:"done"`
	By    string `json:"by"`
}

// NodeStatView: 单来源供流统计。
type NodeStatView struct {
	Label string `json:"label"`
	Bytes int64  `json:"bytes"`
	Segs  int64  `json:"segs"`
}

// TaskView: 任务快照 (UI 数据源)。
type TaskView struct {
	ID      string         `json:"id"`
	Name    string         `json:"name"`
	Proto   string         `json:"proto"` // "HTTP 多源" | "HTTP 直链"
	Source  string         `json:"source"`
	Path    string         `json:"path"`
	Created string         `json:"created"`
	Status  string         `json:"status"` // down | paused | done | error
	Error   string         `json:"error,omitempty"`
	Size    int64          `json:"size"`
	Done    int64          `json:"done"`
	Speed   float64        `json:"speed"`
	Conns   int            `json:"conns"`
	PerNode []NodeStatView `json:"per_node"`
	Sources  []string         `json:"sources,omitempty"` // 任务的源列表 (Label)
	Chunks  []ChunkView    `json:"chunks"`
}

// SessionView: 会话状态 (UI 门控数据源)。
type SessionView struct {
	Mode    string       `json:"mode"` // empty | cluster
	Base    string       `json:"base,omitempty"`
	User    string       `json:"user,omitempty"`
	Error   string       `json:"error,omitempty"`
	Servers []ServerView `json:"servers,omitempty"` // v0.5.0: 已连接的多台服务器
}

// ServerView: 一台已连接的 AFD 服务器 (展示用, 不含凭据)。
type ServerView struct {
	URL  string `json:"url"`
	User string `json:"user"`
}

// LibraryEntry: 文件库条目 — 同名文件在多台服务器上存在时合并成一条,
// Sources 列出各服务器 (点下载 → 这些服务器成为该任务的多个源)。
type LibraryEntry struct {
	Name    string        `json:"name"`
	Size    int64         `json:"size"`
	ModTime string        `json:"mod_time"`
	Sources []LibrarySource `json:"sources"`
}

// LibrarySource: 文件库条目在某一台服务器上的存在。
type LibrarySource struct {
	Server string `json:"server"` // 服务器显示名 (SZ / HK / 域名)
	URL    string `json:"url"`    // base
}

// --- HTTP 客户端 -----------------------------------------------------------

type innerClient struct {
	http *http.Client
	mu   sync.Mutex
	srv  Server // 当前会话 (cookie/token)
}

func (c *innerClient) applyAuth(req *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.srv.Cookie != "" {
		req.Header.Set("Cookie", c.srv.Cookie)
	}
	if c.srv.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.srv.Token)
	}
}

func (c *innerClient) setSession(s Server) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.srv = s
}

// Session: 面板 HTTP 客户端。
type Client struct {
	inner *innerClient
}

// NewClient: 创建面板客户端。
func NewClient() *Client { return &Client{inner: &innerClient{http: &http.Client{}}} }

func (c *Client) setSession(s Server) { c.inner.setSession(s) }

// Login: 面板账号密码登录 → 捕获会话 cookie 与 24h token。
func (c *Client) Login(base, user, pass string) (Server, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		return Server{}, errors.New("面板地址必须以 http(s):// 开头")
	}
	u := base + "/api/web-auth/login"
	body := fmt.Sprintf(`{"username":%q,"password":%q}`, user, pass)
	req, _ := http.NewRequest(http.MethodPost, u, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.inner.http.Do(req)
	if err != nil {
		return Server{}, err
	}
	defer resp.Body.Close()
	var lr struct {
		OK    bool   `json:"ok"`
		Token string `json:"token"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&lr)
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return Server{}, errors.New("用户名或密码错误")
	case resp.StatusCode == http.StatusTooManyRequests:
		return Server{}, errors.New("失败次数过多, 请稍后再试")
	case resp.StatusCode == http.StatusConflict:
		return Server{}, errors.New("该面板未配置登录账号")
	case resp.StatusCode != http.StatusOK:
		return Server{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var cookieVal string
	for _, ck := range resp.Cookies() {
		if ck.Name == sessionCookie {
			cookieVal = ck.Name + "=" + ck.Value
		}
	}
	if cookieVal == "" {
		return Server{}, errors.New("登录成功但未返回会话 cookie")
	}
	srv := Server{URL: base, User: user, Cookie: cookieVal, Token: lr.Token}
	c.setSession(srv)
	return srv, nil
}

// Logout: 通知服务器撤销会话 (best-effort)。
func (c *Client) Logout() {
	c.muLock()
	base := c.inner.srv.URL
	cookie := c.inner.srv.Cookie
	if base == "" || cookie == "" {
		return
	}
	req, _ := http.NewRequest(http.MethodPost, base+"/api/web-auth/logout", nil)
	req.Header.Set("Cookie", cookie)
	resp, err := c.inner.http.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

func (c *Client) muLock() {}

// PanelGet: 带会话的面板 GET (JSON)。
func (c *Client) PanelGet(path string, out interface{}) error {
	c.muLock()
	base := c.inner.srv.URL
	c.muUnlock()
	if base == "" {
		return errors.New("未登录")
	}
	req, _ := http.NewRequest(http.MethodGet, base+path, nil)
	c.inner.applyAuth(req)
	resp, err := c.inner.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &HTTPError{Code: resp.StatusCode}
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out)
}

// HTTPError: 面板请求的非 200 响应。
type HTTPError struct{ Code int }

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d", e.Code) }

func (c *Client) muUnlock() {}

// ListFiles: 列出登录服务器的下载根文件。
func (c *Client) ListFiles() ([]FileEntry, error) {
	var out []FileEntry
	if err := c.PanelGet("/api/files", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// PanelFileStat: 登录服务器上某文件的存在性与大小 (下载前探测)。
func (c *Client) PanelFileStat(name string) (int64, error) {
	var out []FileEntry
	if err := c.PanelGet("/api/files", &out); err != nil {
		return 0, err
	}
	for _, f := range out {
		if f.Name == name && !f.IsDir {
			return f.Size, nil
		}
	}
	return 0, errors.New("文件不存在于服务器下载根")
}

func (c *Client) probeSizeURL(u string) (int64, error) {
	req, _ := http.NewRequest(http.MethodHead, u, nil)
	c.inner.applyAuth(req)
	resp, err := c.inner.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return resp.ContentLength, nil
}

func (c *Client) fetchURL(u string, start, end int64) ([]byte, string, error) {
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	c.inner.applyAuth(req)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	resp, err := c.inner.http.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	finalHost := ""
	if resp.Request != nil && resp.Request.URL != nil {
		finalHost = resp.Request.URL.Host
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return nil, finalHost, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	want := end - start + 1
	buf := make([]byte, want)
	nr, err := io.ReadFull(resp.Body, buf)
	if err != nil && err != io.ErrUnexpectedEOF {
		return nil, finalHost, err
	}
	return buf[:nr], finalHost, nil
}

func (c *Client) fetchDispatch(name string, start, end int64) ([]byte, string, error) {
	c.muLock()
	base := c.inner.srv.URL
	c.muUnlock()
	u := base + "/api/files/download?name=" + url.QueryEscape(name)
	return c.fetchURL(u, start, end)
}

// fetchSource: 按 Source 拉一个分段 —— afd 源带自己的会话凭证 (cookie + token),
// 外部直链不带。跨 host 时 Go 会自动剥掉请求头里的 Authorization, 所以 afd
// 源必须把凭证放进 Cookie (服务端认 afd_session) —— 见 Source.Cookie。
func (c *Client) fetchSource(s Source, start, end int64) ([]byte, string, error) {
	req, _ := http.NewRequest(http.MethodGet, s.URL, nil)
	if s.Cookie != "" {
		req.Header.Set("Cookie", s.Cookie)
	}
	if s.Token != "" {
		req.Header.Set("Authorization", "Bearer "+s.Token)
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	resp, err := c.inner.http.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	finalHost := ""
	if resp.Request != nil && resp.Request.URL != nil {
		finalHost = resp.Request.URL.Host
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return nil, finalHost, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	want := end - start + 1
	buf := make([]byte, want)
	nr, err := io.ReadFull(resp.Body, buf)
	if err != nil && err != io.ErrUnexpectedEOF {
		return nil, finalHost, err
	}
	return buf[:nr], finalHost, nil
}

// --- Manager ---------------------------------------------------------------

// Manager: 管理会话与全部下载任务。
type Manager struct {
	conf         *Config
	cl           *Client
	mu           sync.Mutex
	tasks        map[string]*task
	order        []string
	counter      atomic.Int64
	manifestPath string
	unauthorized atomic.Bool
	onUnauthorizedFn func()
}

type manifestEntry struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	OutDir string `json:"out_dir"`
	Conns  int    `json:"conns"`
	IsURL  bool   `json:"is_url"`
	URL    string `json:"url,omitempty"`
}

// NewManager: 创建任务管理器 (加载配置 + 恢复任务清单)。
func NewManager() (*Manager, error) {
	conf, err := LoadConfig()
	if err != nil {
		return nil, err
	}
	m := &Manager{
		conf: conf, cl: NewClient(), tasks: map[string]*task{},
		manifestPath: filepath.Join(filepath.Dir(ConfigPath()), "afd-client-tasks.json"),
	}
	m.cl.setSession(conf.currentServer())
	m.loadManifest()
	return m, nil
}

func (c *Config) currentServer() Server {
	if len(c.Servers) > 0 {
		return c.Servers[0]
	}
	return Server{}
}

func (m *Manager) saveManifest() {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []manifestEntry
	for _, id := range m.order {
		if t, ok := m.tasks[id]; ok {
			out = append(out, manifestEntry{ID: id, Name: t.name, OutDir: filepath.Dir(t.outPath), Conns: t.conns})
		}
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	_ = os.WriteFile(m.manifestPath, b, 0o600)
}

func (m *Manager) loadManifest() {
	b, err := os.ReadFile(m.manifestPath)
	if err != nil {
		return
	}
	var entries []manifestEntry
	if json.Unmarshal(b, &entries) != nil {
		return
	}
	for _, e := range entries {
		outPath := filepath.Join(e.OutDir, filepath.Base(e.Name))
		st := loadEngineState(outPath, e.Conns, -1)
		var size, done int64
		for _, ch := range st.Chunks {
			size += ch.End - ch.Start + 1
			if ch.Done {
				done += ch.End - ch.Start + 1
			}
		}
		if size == 0 {
			continue
		}
		id := e.ID
		if id == "" {
			id = fmt.Sprintf("r%03d", m.counter.Add(1))
		}
		t := m.newTask(id, e.Name, outPath, e.Conns, nil, size, engineChunks(st))
		t.doneBytes.Store(done)
		m.tasks[id] = t
		m.order = append(m.order, id)
	}
}

// Session: 当前会话状态。
// v0.4.0: 判据是"真的有 web 会话" (afd_session cookie), 不是"配置里有地址"。
// Session: 当前会话状态 (v0.5.0: 多服务器)。
func (m *Manager) Session() SessionView {
	m.mu.Lock()
	servers := make([]ServerView, 0, len(m.conf.Servers))
	for _, s := range m.conf.Servers {
		if s.Cookie == "" {
			continue
		}
		servers = append(servers, ServerView{URL: s.URL, User: s.User})
	}
	m.mu.Unlock()
	if len(servers) == 0 {
		return SessionView{Mode: "empty"}
	}
	return SessionView{Mode: "cluster", Servers: servers, Base: servers[0].URL, User: servers[0].User}
}

// RememberedURL: 上次用过的服务器地址 (登录页预填; 不是凭据)。
func (m *Manager) RememberedURL() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conf.RememberedURL
}

// Login: 登录面板 → 解锁集群功能。
// Login: 登录并**追加**一台 AFD 服务器 (v0.5.0: 多服务器 —— 同一文件在多台
// AFD 上都存在时, 它们自动成为同一个任务的多个源)。
func (m *Manager) Login(base, user, pass string) (SessionView, error) {
	srv, err := m.cl.Login(base, user, pass)
	if err != nil {
		return SessionView{}, err
	}
	m.mu.Lock()
	// 同地址则替换 (重新登录)
	replaced := false
	for i, s := range m.conf.Servers {
		if s.URL == srv.URL {
			m.conf.Servers[i] = srv
			replaced = true
			break
		}
	}
	if !replaced {
		m.conf.Servers = append(m.conf.Servers, srv)
	}
	m.conf.RememberedURL = ""
	m.mu.Unlock()
	if err := m.conf.save(); err != nil {
		return SessionView{}, err
	}
	m.unauthorized.Store(false)
	return m.Session(), nil
}

// Disconnect: 断开指定服务器 (v0.5.0)。idx = Session().Servers 下标。
func (m *Manager) Disconnect(idx int) {
	m.mu.Lock()
	servers := make([]Server, 0, len(m.conf.Servers))
	for i, s := range m.conf.Servers {
		if i == idx {
			if len(m.conf.Servers) > 0 {
				m.conf.RememberedURL = s.URL
			}
			continue
		}
		servers = append(servers, s)
	}
	m.conf.Servers = servers
	m.mu.Unlock()
	_ = m.conf.save()
}

// Logout: 断开全部服务器 (v0.5.0)。
func (m *Manager) Logout() {
	m.cl.Logout()
	m.mu.Lock()
	for _, s := range m.conf.Servers {
		m.conf.RememberedURL = s.URL
		break
	}
	m.conf.Servers = nil
	m.mu.Unlock()
	_ = m.conf.save()
}

// Unauthorized: 会话是否已过期 (UI 轮询据此弹登录页)。
func (m *Manager) Unauthorized() bool { return m.unauthorized.Load() }

func (m *Manager) markUnauthorized() {
	m.unauthorized.Store(true)
	m.mu.Lock()
	fn := m.onUnauthorizedFn
	m.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// --- 任务 -----------------------------------------------------------------

type nodeStat struct {
	bytes atomic.Int64
	segs  atomic.Int64
}

type chunk struct {
	start, end int64
	done       bool
	busy       bool
	by         string
}

// Source: 任务的一个下载源。
//
// 多源下载器模型 (v0.5.0): 一个任务带多个源, 客户端把分段摊给各源并发拉。
//   - Kind="url": 普通 HTTP 直链 (游客可用)
//   - Kind="afd": 某台已登录 AFD 服务器的文件直链 (带该服务器会话凭证)
type Source struct {
	URL    string `json:"url"`
	Label  string `json:"label"`  // 展示名: "SZ" / "HK" / 域名 / "外部"
	Cookie string `json:"cookie"` // afd 源: afd_session cookie
	Token  string `json:"token"`  // afd 源: Bearer 兜底
	Kind   string `json:"kind"`   // url | afd
}

// sourceState: 单源的运行时状态 (分段调度用)。
type sourceState struct {
	src     Source
	bytes   atomic.Int64
	segs    atomic.Int64
	fails   atomic.Int64 // 连续失败次数
	down    atomic.Bool // 连续失败超限 → 暂停使用
	rrIndex atomic.Int64 // round-robin 游标
}

type task struct {
	id      string
	name    string
	outPath string
	conns   int
	sources []*sourceState
	size    int64
	created time.Time
	mu      sync.Mutex
	chunks  []chunk
	paused  bool
	errStr  string
	speed   float64
	lastDone int64
	lastT   time.Time
	started bool

	doneBytes atomic.Int64
	perNode   map[string]*nodeStat
	statMu    sync.Mutex
	workers   sync.WaitGroup
	cancel    chan struct{}
}

// pickSource: 选一个可用源 — round-robin 起手, 已提供字节最少优先;
// 连续失败超限的源跳过 (不影响其它源继续供流)。
func (t *task) pickSource() *sourceState {
	if len(t.sources) == 0 {
		return nil
	}
	best := (*sourceState)(nil)
	start := t.sources[0].rrIndex.Add(1) - 1
	for i := 0; i < len(t.sources); i++ {
		s := t.sources[(int(start)+i)%len(t.sources)]
		if s.down.Load() {
			continue
		}
		if best == nil || s.bytes.Load() < best.bytes.Load() {
			best = s
		}
	}
	return best
}

func (m *Manager) newTask(id, name, outPath string, conns int, sources []Source, size int64, chunks []chunk) *task {
	states := make([]*sourceState, 0, len(sources))
	for _, s := range sources {
		states = append(states, &sourceState{src: s})
	}
	t := &task{
		id: id, name: name, outPath: outPath, conns: conns, sources: states,
		size: size, chunks: chunks,
		created: time.Now(), perNode: map[string]*nodeStat{}, cancel: make(chan struct{}),
	}
	return t
}

func (t *task) status() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.errStr != "" {
		return "error"
	}
	var done int64
	for i := range t.chunks {
		if t.chunks[i].done {
			done += t.chunks[i].end - t.chunks[i].start + 1
		}
	}
	if done >= t.size {
		return "done"
	}
	if t.paused {
		return "paused"
	}
	return "down"
}

func (t *task) startWorkers(m *Manager) {
	t.mu.Lock()
	t.paused = false
	t.errStr = ""
	if t.started {
		t.mu.Unlock()
		return
	}
	t.started = true
	t.mu.Unlock()
	go func() {
		t.workers.Wait()
		t.mu.Lock()
		t.started = false
		t.mu.Unlock()
		select {
		case <-t.cancel:
			return
		default:
		}
		if t.status() == "down" {
			t.mu.Lock()
			t.paused = true
			t.mu.Unlock()
		}
		m.saveManifest()
	}()
	m.mu.Lock()
	cl := m.cl
	m.mu.Unlock()
	for w := 0; w < t.conns; w++ {
		t.workers.Add(1)
		go t.worker(m, cl, w)
	}
}

func (t *task) worker(m *Manager, cl *Client, w int) {
	defer t.workers.Done()
	for {
		select {
		case <-t.cancel:
			return
		default:
		}
		t.mu.Lock()
		paused := t.paused
		t.mu.Unlock()
		if paused {
			select {
			case <-t.cancel:
				return
			case <-time.After(300 * time.Millisecond):
				continue
			}
		}
		t.mu.Lock()
		idx := -1
		for i := range t.chunks {
			if !t.chunks[i].done && !t.chunks[i].busy {
				idx = i
				t.chunks[i].busy = true
				break
			}
		}
		t.mu.Unlock()
		if idx < 0 {
			return
		}
		t.mu.Lock()
		ch := t.chunks[idx]
		t.mu.Unlock()
		var lastErr error
		// 多源调度 (v0.5.0): 每段独立选源 — 优先"提供字节最少"的可用源;
		// 某源失败 → 立刻换下一个源重试 (单个源挂掉不影响其余源供流);
		// 所有源都试过仍失败才算这段失败。
		tried := map[*sourceState]bool{}
		for attempt := 0; attempt < MaxChunkRetry*len(t.sources)+1; attempt++ {
			select {
			case <-t.cancel:
				return
			default:
			}
			t.mu.Lock()
			paused := t.paused
			t.mu.Unlock()
			if paused {
				lastErr = errors.New("已暂停")
				break
			}
			ss := t.pickSource()
			if ss == nil {
				lastErr = errors.New("所有源均不可用")
				break
			}
			if tried[ss] && len(tried) >= len(t.sources) {
				// 所有源都试过一轮 → 退避后重试新一轮
				tried = map[*sourceState]bool{}
				time.Sleep(time.Duration(attempt+1) * time.Second)
			}
			tried[ss] = true
			var data []byte
			var host string
			var err error
			data, host, err = cl.fetchSource(ss.src, ch.start, ch.end)
			if err == nil && int64(len(data)) == ch.end-ch.start+1 {
				f, oerr := os.OpenFile(t.outPath, os.O_CREATE|os.O_RDWR, 0o644)
				if oerr != nil {
					lastErr = oerr
				} else {
					_, werr := f.WriteAt(data, ch.start)
					f.Close()
					if werr != nil {
						lastErr = werr
					} else {
						label := ss.src.Label
						if label == "" {
							label = host
						}
						st := t.statFor(label)
						st.bytes.Add(int64(len(data)))
						st.segs.Add(1)
						ss.bytes.Add(int64(len(data)))
						ss.segs.Add(1)
						ss.fails.Store(0)
						ss.down.Store(false)
						t.doneBytes.Add(int64(len(data)))
						t.mu.Lock()
						t.chunks[idx].done = true
						t.chunks[idx].by = label
						t.mu.Unlock()
						t.saveState()
						lastErr = nil
						break
					}
				}
			} else if err == nil {
				lastErr = fmt.Errorf("短读 %d/%d", len(data), ch.end-ch.start+1)
			} else {
				lastErr = err
				ss.fails.Add(1)
				if ss.fails.Load() >= int64(MaxChunkRetry) {
					ss.down.Store(true) // 该源连续失败超限 → 停用
				}
				var he *HTTPError
				if errors.As(err, &he) && he.Code == http.StatusUnauthorized && ss.src.Kind == "afd" {
					m.markUnauthorized()
				}
			}
			if lastErr != nil {
				time.Sleep(200 * time.Millisecond)
			}
		}
		if lastErr != nil {
			t.mu.Lock()
			t.errStr = fmt.Sprintf("分段 [%d-%d] 重试 %d 次仍失败: %v", ch.start, ch.end, MaxChunkRetry, lastErr)
			t.paused = true
			t.chunks[idx].busy = false
			t.mu.Unlock()
			return
		}
	}
}

func (t *task) statFor(label string) *nodeStat {
	t.statMu.Lock()
	defer t.statMu.Unlock()
	st, ok := t.perNode[label]
	if !ok {
		st = &nodeStat{}
		t.perNode[label] = st
	}
	return st
}

func (t *task) saveState() {
	t.mu.Lock()
	st := engineState{Size: t.size, Chunks: make([]chunkState, len(t.chunks))}
	for i, ch := range t.chunks {
		st.Chunks[i] = chunkState{Start: ch.start, End: ch.end, Done: ch.done, By: ch.by}
	}
	t.mu.Unlock()
	b, _ := json.Marshal(st)
	_ = os.WriteFile(t.outPath+stateSuffix, b, 0o600)
}

// StartURL: 单源直链下载 (游客可用) — StartMultiTask 的特例。
func (m *Manager) StartURL(rawURL, outDir string, conns int) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("仅支持 http(s):// 链接")
	}
	name := filepath.Base(u.Path)
	if name == "" || name == "/" || name == "." {
		name = "download.bin"
	}
	host := u.Host
	return m.StartMultiTask(name, []Source{{URL: rawURL, Label: host, Kind: "url"}}, outDir, conns)
}

// StartMultiTask v0.5.0: 多源分段下载 — 一个任务带多个源, 客户端把分段摊给
// 各源并发拉 (源的调度见 task.pickSource)。size 由第一个可用源探测。
func (m *Manager) StartMultiTask(name string, sources []Source, outDir string, conns int) (string, error) {
	if len(sources) == 0 {
		return "", errors.New("至少需要一个下载源")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("任务名不能为空")
	}
	if conns < 1 {
		conns = 1
	}
	if outDir == "" {
		outDir, _ = os.Getwd()
	}
	outPath := filepath.Join(outDir, filepath.Base(name))
	m.mu.Lock()
	for _, t := range m.tasks {
		if t.name == name && t.outPath == outPath && t.status() != "done" {
			m.mu.Unlock()
			return "", errors.New("相同任务已在列表中")
		}
	}
	m.mu.Unlock()

	// 探测大小: 依次试各源, 第一个成功的即用其大小
	var size int64
	var probeErr error
	for _, s := range sources {
		if s.Kind == "afd" {
			// afd 源: 用该服务器的会话探测 (HEAD)
			if sz, err := m.probeSourceSize(s); err == nil {
				size = sz
				break
			} else {
				probeErr = err
				continue
			}
		}
		sz, err := m.cl.probeSizeURL(s.URL)
		if err == nil {
			size = sz
			probeErr = nil
			break
		}
		probeErr = err
	}
	if size <= 0 {
		return "", fmt.Errorf("探测文件大小失败: %v", probeErr)
	}

	id := fmt.Sprintf("m%03d", m.counter.Add(1))
	t := m.newTask(id, name, outPath, conns, sources, size, buildChunks(size))
	m.mu.Lock()
	m.tasks[id] = t
	m.order = append(m.order, id)
	m.mu.Unlock()
	m.saveManifest()
	t.saveState()
	t.startWorkers(m)
	return id, nil
}

// probeSourceSize: 用 afd 源的凭证 HEAD 探测大小。
func (m *Manager) probeSourceSize(s Source) (int64, error) {
	req, _ := http.NewRequest(http.MethodHead, s.URL, nil)
	if s.Cookie != "" {
		req.Header.Set("Cookie", s.Cookie)
	}
	if s.Token != "" {
		req.Header.Set("Authorization", "Bearer "+s.Token)
	}
	resp, err := m.cl.inner.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return resp.ContentLength, nil
}

// Start: 已登录服务器上的文件 → 多源任务 (在所有已登录服务器匹配同名文件)。
func (m *Manager) Start(name, outDir string, conns int) (string, error) {
	if m.Session().Mode != "cluster" {
		return "", errors.New("未登录服务器")
	}
	name = strings.TrimSpace(name)
	if name == "" || filepath.IsAbs(name) {
		return "", errors.New("name 必须是服务器下载根相对路径")
	}
	sources, err := m.sourcesForFile(name)
	if err != nil {
		return "", err
	}
	return m.StartMultiTask(filepath.Base(name), sources, outDir, conns)
}

// ClusterNodes: 登录服务器自报的集群成员 (bt/status nodes, 仅登录态可见)。
func (m *Manager) ClusterNodes() ([]NodeView, error) {
	if m.Session().Mode != "cluster" {
		return nil, errors.New("未登录")
	}
	var payload struct {
		Data struct {
			Nodes []struct {
				Name   string `json:"name"`
				Addr   string `json:"addr"`
				Status string `json:"status"`
				ID     string `json:"id"`
			} `json:"nodes"`
		} `json:"data"`
	}
	if err := m.cl.PanelGet("/api/bt/status", &payload); err != nil {
		var he *HTTPError
		if errors.As(err, &he) && he.Code == http.StatusUnauthorized {
			m.markUnauthorized()
		}
		return nil, err
	}
	out := make([]NodeView, 0, len(payload.Data.Nodes))
	for _, n := range payload.Data.Nodes {
		if n.ID == "__bt_peers__" { continue } // 面板伪条目: BT 对端聚合, 非真实成员
		out = append(out, NodeView{Name: n.Name, Addr: n.Addr, Status: n.Status, ID: n.ID, IsLocal: false})
	}
	return out, nil
}

func hostLabelOf(host string) string { return host }

// Pause / Resume / Remove / States -----------------------------------------

// Pause: 暂停任务。
func (m *Manager) Pause(id string) {
	m.mu.Lock()
	t, ok := m.tasks[id]
	m.mu.Unlock()
	if ok {
		t.mu.Lock()
		t.paused = true
		t.mu.Unlock()
	}
}

// Resume: 继续 (error 态清错重启)。
func (m *Manager) Resume(id string) {
	m.mu.Lock()
	t, ok := m.tasks[id]
	m.mu.Unlock()
	if !ok || t.status() == "done" {
		return
	}
	t.mu.Lock()
	t.errStr = ""
	t.mu.Unlock()
	t.startWorkers(m)
}

// Remove: 移除任务与断点状态 (磁盘文件保留)。
func (m *Manager) Remove(id string) {
	m.mu.Lock()
	t, ok := m.tasks[id]
	if ok {
		for i, oid := range m.order {
			if oid == id {
				m.order = append(m.order[:i], m.order[i+1:]...)
				break
			}
		}
	}
	m.mu.Unlock()
	if !ok {
		return
	}
	t.mu.Lock()
	t.paused = true
	t.mu.Unlock()
	close(t.cancel)
	t.workers.Wait()
	_ = os.Remove(t.outPath + stateSuffix)
	m.mu.Lock()
	delete(m.tasks, id)
	m.mu.Unlock()
	m.saveManifest()
}

// States: 全部任务快照。
func (m *Manager) States() []TaskView {
	m.mu.Lock()
	ids := append([]string(nil), m.order...)
	tasks := make([]*task, 0, len(ids))
	for _, id := range ids {
		tasks = append(tasks, m.tasks[id])
	}
	m.mu.Unlock()

	now := time.Now()
	out := make([]TaskView, 0, len(tasks))
	for _, t := range tasks {
		st := t.status()
		done := t.doneBytes.Load()
		var speed float64
		t.mu.Lock()
		dt := now.Sub(t.lastT).Seconds()
		if dt > 0.2 && st == "down" {
			raw := float64(done-t.lastDone) / dt / (1 << 20)
			if t.speed == 0 {
				t.speed = raw
			} else {
				t.speed = t.speed*0.5 + raw*0.5
			}
			t.lastDone = done
			t.lastT = now
		}
		speed = t.speed
		errStr := t.errStr
		outPath := t.outPath
		created := t.created
		conns := t.conns
		// 协议标签: 多源 = "多源下载"; 单源外部直链 = "HTTP 直链"
		proto := "HTTP 直链"
		var srcList []string
		if len(t.sources) > 1 {
			proto = "多源下载"
		}
		for _, s := range t.sources {
			lbl := s.src.Label
			if lbl == "" {
				lbl = s.src.URL
			}
			srcList = append(srcList, lbl)
		}
		t.mu.Unlock()

		t.statMu.Lock()
		var per []NodeStatView
		for label, s := range t.perNode {
			per = append(per, NodeStatView{Label: label, Bytes: s.bytes.Load(), Segs: s.segs.Load()})
		}
		t.statMu.Unlock()
		sort.Slice(per, func(i, j int) bool { return per[i].Label < per[j].Label })

		t.mu.Lock()
		chunks := make([]ChunkView, len(t.chunks))
		for i, ch := range t.chunks {
			chunks[i] = ChunkView{Start: ch.start, End: ch.end, Done: ch.done, By: ch.by}
		}
		src := ""
		if len(srcList) > 0 {
			src = srcList[0]
		}
		t.mu.Unlock()

		var doneCount int64
		for _, cv := range chunks {
			if cv.Done {
				doneCount++
			}
		}
		_ = doneCount

		out = append(out, TaskView{
			ID: t.id, Name: t.name, Proto: proto, Source: src, Path: outPath,
			Created: created.Format("01-02 15:04"), Status: st, Error: errStr,
			Size: t.size, Done: done, Speed: speed, Conns: conns,
			PerNode: per, Chunks: chunks, Sources: srcList,
		})
	}
	return out
}

// --- 断点状态 -------------------------------------------------------------

type engineState struct {
	Size   int64        `json:"size"`
	Chunks []chunkState `json:"chunks"`
}

type chunkState struct {
	Start int64  `json:"start"`
	End   int64  `json:"end"`
	Done  bool   `json:"done"`
	By    string `json:"by,omitempty"`
}

func buildChunks(total int64) []chunk {
	var chunks []chunk
	for start := int64(0); start < total; start += ChunkSize {
		end := start + ChunkSize - 1
		if end > total-1 {
			end = total - 1
		}
		chunks = append(chunks, chunk{start: start, end: end})
	}
	return chunks
}

func buildEngineState(total int64) engineState {
	var chunks []chunkState
	for start := int64(0); start < total; start += ChunkSize {
		end := start + ChunkSize - 1
		if end > total-1 {
			end = total - 1
		}
		chunks = append(chunks, chunkState{Start: start, End: end})
	}
	return engineState{Size: total, Chunks: chunks}
}

func engineChunks(st engineState) []chunk {
	out := make([]chunk, len(st.Chunks))
	for i, c := range st.Chunks {
		out[i] = chunk{start: c.Start, end: c.End, done: c.Done, by: c.By}
	}
	return out
}

func loadEngineState(outPath string, conns int, wantSize int64) engineState {
	if wantSize <= 0 {
		b, err := os.ReadFile(outPath + stateSuffix)
		if err != nil {
			return engineState{}
		}
		var loaded engineState
		if json.Unmarshal(b, &loaded) != nil {
			return engineState{}
		}
		return loaded
	}
	st := buildEngineState(wantSize)
	b, err := os.ReadFile(outPath + stateSuffix)
	if err != nil {
		return st
	}
	var loaded engineState
	if json.Unmarshal(b, &loaded) != nil || loaded.Size != wantSize || len(loaded.Chunks) == 0 {
		return st
	}
	return loaded
}

// SetOnUnauthorized: 注册会话过期回调 (app 层; nil 安全)。
func (m *Manager) SetOnUnauthorized(fn func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onUnauthorizedFn = fn
}

// ListFiles: 列出登录服务器下载根文件 (未登录报错)。
// v0.3.1: 面板回 401 → 标记会话失效 (前端轮询到即弹回登录页)。
func (m *Manager) ListFiles() ([]FileEntry, error) {
	if m.Session().Mode != "cluster" {
		return nil, errors.New("未登录服务器")
	}
	files, err := m.cl.ListFiles()
	if err != nil {
		var he *HTTPError
		if errors.As(err, &he) && he.Code == http.StatusUnauthorized {
			m.markUnauthorized()
		}
	}
	return files, err
}

// DefaultDir: 默认下载目录 (前端设置页展示)。
func (m *Manager) DefaultDir() string { return "" }

// --- v0.5.0: 多服务器文件库 + 多源构造 --------------------------------------

// serverLabel: 服务器显示名 — 取 URL 主机名去端口; 同一集群的机器可用
// 自定义名 (配置里 servers[].name 未用, 先用主机名, 前端可再美化)。
func serverLabel(base string) string {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return base
	}
	return u.Hostname()
}

// serverLabels: 为所有已登录服务器分配**唯一**显示名 (hostname 重复则补端口) —
// 文件库按 label 合并来源, label 撞车会把两个源并成一个。
func (m *Manager) serverLabels() map[string]string {
	servers := m.loggedServers()
	labels := make(map[string]string, len(servers))
	used := map[string]int{}
	for _, s := range servers {
		base := serverLabel(s.URL)
		n := used[base]
		used[base] = n + 1
		lbl := base
		if n > 0 {
			if u, err := url.Parse(s.URL); err == nil && u.Port() != "" {
				lbl = base + ":" + u.Port()
			} else {
				lbl = base + " (" + strconv.Itoa(n+1) + ")"
			}
		}
		labels[s.URL] = lbl
	}
	return labels
}

// loggedServers: 已登录 (有会话) 的服务器列表。
func (m *Manager) loggedServers() []Server {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Server, 0, len(m.conf.Servers))
	for _, s := range m.conf.Servers {
		if s.Cookie != "" {
			out = append(out, s)
		}
	}
	return out
}

// FileLibrary: 各已登录服务器下载根的文件, 按文件名合并 —— 同名文件在
// 多台 AFD 上都存在 → 合并成一条, Sources 列出所有持有它的服务器
// (下载时它们成为这个任务的多个源)。
func (m *Manager) FileLibrary() ([]LibraryEntry, error) {
	servers := m.loggedServers()
	if len(servers) == 0 {
		return nil, errors.New("未连接服务器")
	}
	labels := m.serverLabels()
	type agg struct {
		entry   LibraryEntry
		bySrv   map[string]bool
	}
	order := []string{}
	aggMap := map[string]*agg{}
	for _, srv := range servers {
		c := NewClient()
		c.setSession(srv)
		files, err := c.ListFiles()
		if err != nil {
			continue // 单台失败不影响其它
		}
		label := labels[srv.URL]
		for _, f := range files {
			if f.IsDir {
				continue
			}
			a, ok := aggMap[f.Name]
			if !ok {
				a = &agg{entry: LibraryEntry{Name: f.Name, Size: f.Size, ModTime: f.ModTime}, bySrv: map[string]bool{}}
				aggMap[f.Name] = a
				order = append(order, f.Name)
			}
			if !a.bySrv[label] {
				a.bySrv[label] = true
				a.entry.Sources = append(a.entry.Sources, LibrarySource{Server: label, URL: srv.URL})
			}
		}
	}
	out := make([]LibraryEntry, 0, len(order))
	for _, n := range order {
		out = append(out, aggMap[n].entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// sourcesForFile: 在所有已登录服务器上找同名文件 → 生成多源列表。
// 每个源带该服务器自己的会话凭证 (cookie + token)。
func (m *Manager) sourcesForFile(name string) ([]Source, error) {
	servers := m.loggedServers()
	if len(servers) == 0 {
		return nil, errors.New("未连接服务器")
	}
	base := filepath.Base(name)
	labels := m.serverLabels()
	var out []Source
	for _, srv := range servers {
		c := NewClient()
		c.setSession(srv)
		files, err := c.ListFiles()
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir || f.Name != base {
				continue
			}
			out = append(out, Source{
				URL:    strings.TrimRight(srv.URL, "/") + "/api/files/download?name=" + url.QueryEscape(base),
				Label:  labels[srv.URL],
				Cookie: srv.Cookie,
				Token:  srv.Token,
				Kind:   "afd",
			})
			break
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("所有服务器上都没有 %s", base)
	}
	return out, nil
}

// BuildMultiSourceTask: 文件库条目 → 多源下载任务 (所有持有该文件的服务器
// 都成为源)。这是"多元下载"的主入口。
func (m *Manager) BuildMultiSourceTask(name, outDir string, conns int) (string, error) {
	sources, err := m.sourcesForFile(name)
	if err != nil {
		return "", err
	}
	return m.StartMultiTask(filepath.Base(name), sources, outDir, conns)
}
