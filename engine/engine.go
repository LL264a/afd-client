// Package engine: AFD 客户端下载引擎。
//
// engine.go — 任务管理器与会话。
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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// sessionCookie: 面板会话 cookie 名。
const sessionCookie = "afd_session"

// FileEntry 已移至 library.go。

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

// SourceHealthView: 单源健康度 —— 让 UI 看得见"这个源在拖后腿"。
type SourceHealthView struct {
	Label string  `json:"label"`
	Bytes int64   `json:"bytes"`
	Segs  int64   `json:"segs"`
	Fails int64   `json:"fails"`          // 连续失败次数
	Down  bool    `json:"down"`           // 已被停用 (连续失败超限)
	Speed float64 `json:"speed_mb_s"`     // 实测吞吐 EWMA (MB/s; 0 = 尚无样本)
}

// TaskView: 任务快照 (UI 数据源)。
type TaskView struct {
	ID      string             `json:"id"`
	Name    string             `json:"name"`
	Proto   string             `json:"proto"` // "多源下载" | "HTTP 直链"
	Source  string             `json:"source"`
	Path    string             `json:"path"`
	Created string             `json:"created"`
	Status  string             `json:"status"` // down | paused | queued | done | error
	Error   string             `json:"error,omitempty"`
	Size    int64              `json:"size"`
	Done    int64              `json:"done"`
	Speed   float64            `json:"speed"`
	Conns   int                `json:"conns"`
	PerNode []NodeStatView     `json:"per_node"`
	Sources []string           `json:"sources,omitempty"` // 任务的源列表 (Label)
	Health  []SourceHealthView `json:"health,omitempty"`  // 各源健康度
	Chunks  []ChunkView        `json:"chunks"`
}

// SessionView: 会话状态 (UI 门控数据源)。
type SessionView struct {
	Mode    string       `json:"mode"` // empty | cluster
	Base    string       `json:"base,omitempty"`
	User    string       `json:"user,omitempty"`
	Error   string       `json:"error,omitempty"`
	Servers []ServerView `json:"servers,omitempty"` // 已连接的多台服务器
}

// ServerView: 一台已连接的 AFD 服务器 (展示用, 不含凭据)。
type ServerView struct {
	URL  string `json:"url"`
	User string `json:"user"`
}

// SettingsView: 客户端设置 (UI 设置页)。
type SettingsView struct {
	DownloadDir   string `json:"download_dir"`
	MaxConcurrent int    `json:"max_concurrent"` // 0 = 不限
	ChunkMB       int    `json:"chunk_mb"`
	PinEntry      bool   `json:"pin_entry"` // 锁定入口节点 (拒跟 302 到其它节点)
}

// Manager: 管理会话与全部下载任务。
type Manager struct {
	conf             *Config
	cl               *Client
	mu               sync.Mutex
	tasks            map[string]*task
	order            []string
	counter          atomic.Int64
	manifestPath     string
	unauthorized     atomic.Bool
	onUnauthorizedFn func()

	// 并发调度: active = 正在跑的任务数, pending = 排队中的任务 id。
	// 两者的读写都在 m.mu 下; task.slotHeld 也由 m.mu 保护。
	active  int
	pending []string

	// manifestMu: 串行化任务清单的落盘 (见 saveManifest)。
	manifestMu sync.Mutex

	// 节点显示名缓存 (见 nodeNamesFor): key = 服务器 URL, TTL 5 分钟。
	nodeNameMu    sync.Mutex
	nodeNameCache map[string]*nodeNamesEntry
}

// nodeNamesEntry: 一台服务器的 "调度目标 host → 节点显示名" 快照。
type nodeNamesEntry struct {
	names map[string]string
	at    time.Time
}

// manifestEntry: 任务清单 (落盘, 供重启后恢复)。
//
// Sources 只存地址与标签, **不存 cookie/token** —— 恢复时按服务器地址
// 重新挂凭证 (凭证只活在配置与会话里)。
type manifestEntry struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	RelPath   string          `json:"rel_path,omitempty"`
	OutDir    string          `json:"out_dir"`
	Conns     int             `json:"conns"`
	Stream    bool            `json:"stream,omitempty"`
	ChunkSize int64           `json:"chunk_size,omitempty"`
	Sources   []Source        `json:"sources,omitempty"`
	PerNode   []NodeStatView  `json:"per_node,omitempty"` // 各源贡献持久化 (重启不归零)
	NameMap   map[string]string `json:"name_map,omitempty"` // 调度目标 host → 节点显示名 (重启后标签不换名)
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
	m.cl.setSession(m.currentServer())
	m.loadManifest()
	return m, nil
}

// currentServer: 第一台已登录的服务器 (面板 API 走它)。
func (m *Manager) currentServer() Server {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conf.currentServer()
}

func (m *Manager) client() *Client { return m.cl }

// --- 设置 -------------------------------------------------------------------

// DownloadDir: 当前生效的下载目录。
func (m *Manager) DownloadDir() string {
	m.mu.Lock()
	dir := m.conf.DownloadDir
	m.mu.Unlock()
	if dir != "" {
		return dir
	}
	return DefaultDownloadDir()
}

// SetDownloadDir: 改默认下载目录 (空 = 回到系统默认)。
func (m *Manager) SetDownloadDir(dir string) error {
	m.mu.Lock()
	m.conf.DownloadDir = strings.TrimSpace(dir)
	m.mu.Unlock()
	return m.conf.save()
}

// SetMaxConcurrent: 同时下载的任务数上限 (0 = 不限)。
func (m *Manager) SetMaxConcurrent(n int) error {
	if n < 0 {
		n = 0
	}
	m.mu.Lock()
	m.conf.MaxConcurrent = n
	m.mu.Unlock()
	return m.conf.save()
}

// SetChunkMB: 分段大小 (MB)。只影响新建任务。
func (m *Manager) SetChunkMB(n int) error {
	switch {
	case n <= 0:
		n = 0
	case n > 64:
		n = 64
	}
	m.mu.Lock()
	m.conf.ChunkMB = n
	m.mu.Unlock()
	return m.conf.save()
}

// SetPinEntry: 锁定入口节点 (不跟随 302 到集群其它节点)。只影响新建任务。
func (m *Manager) SetPinEntry(on bool) error {
	m.mu.Lock()
	m.conf.PinEntry = on
	m.mu.Unlock()
	return m.conf.save()
}

// PinEntry: 当前锁定入口节点设置。
func (m *Manager) PinEntry() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conf.PinEntry
}

// Settings: 当前设置。
func (m *Manager) Settings() SettingsView {
	m.mu.Lock()
	v := SettingsView{
		DownloadDir:   m.conf.DownloadDir,
		MaxConcurrent: m.conf.MaxConcurrent,
		ChunkMB:       m.conf.ChunkMB,
		PinEntry:      m.conf.PinEntry,
	}
	m.mu.Unlock()
	if v.DownloadDir == "" {
		v.DownloadDir = DefaultDownloadDir()
	}
	if v.ChunkMB == 0 {
		v.ChunkMB = int(ChunkSize >> 20)
	}
	return v
}

// chunkSize: 生效的分段大小 (字节)。
func (m *Manager) chunkSize() int64 {
	m.mu.Lock()
	mb := m.conf.ChunkMB
	m.mu.Unlock()
	if mb <= 0 {
		return ChunkSize
	}
	return int64(mb) << 20
}

// resolveOutDir: 出参为空 → 用设置的下载目录 (v0.6.0: 之前回落到进程 CWD,
// 文件全落在程序启动目录)。
func (m *Manager) resolveOutDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return m.DownloadDir()
	}
	return dir
}

// --- 会话 -------------------------------------------------------------------

// Session: 当前会话状态。
// 判据是"真的有凭据": web 会话 cookie 或面板签发的 API Key (v0.8.3
// 支持 API Key 直连 —— 浏览器面板里签发, 客户端免密码登录)。
func (m *Manager) Session() SessionView {
	m.mu.Lock()
	servers := make([]ServerView, 0, len(m.conf.Servers))
	for _, s := range m.conf.Servers {
		if s.Cookie == "" && s.Token == "" {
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

// Login: 登录并**追加**一台 AFD 服务器 (多服务器 —— 同一文件在多台 AFD 上
// 都存在时, 它们自动成为同一个任务的多个源)。
func (m *Manager) Login(base, user, pass string) (SessionView, error) {
	srv, err := m.cl.Login(base, user, pass)
	if err != nil {
		return SessionView{}, err
	}
	m.mu.Lock()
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
	cur := m.conf.currentServer()
	m.mu.Unlock()
	if err := m.conf.save(); err != nil {
		return SessionView{}, err
	}
	m.cl.setSession(cur)
	m.unauthorized.Store(false)
	return m.Session(), nil
}

// Disconnect: 断开指定服务器 (按地址 —— v0.5.0 用下标, 但下标来自过滤后的
// 列表, 与配置里的下标可能对不上, 会断错机器)。
func (m *Manager) Disconnect(base string) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	m.mu.Lock()
	var removed *Server
	servers := make([]Server, 0, len(m.conf.Servers))
	for _, s := range m.conf.Servers {
		if strings.TrimRight(s.URL, "/") == base {
			cp := s
			removed = &cp
			m.conf.RememberedURL = s.URL
			continue
		}
		servers = append(servers, s)
	}
	m.conf.Servers = servers
	cur := m.conf.currentServer()
	m.mu.Unlock()
	if removed != nil {
		// 通知服务器撤销会话 (best-effort)
		m.cl.LogoutServer(*removed)
	}
	m.cl.setSession(cur)
	_ = m.conf.save()
}

// Logout: 断开全部服务器 (逐台通知服务器撤销会话)。
func (m *Manager) Logout() {
	m.mu.Lock()
	servers := append([]Server(nil), m.conf.Servers...)
	for _, s := range servers {
		if s.URL != "" {
			m.conf.RememberedURL = s.URL
			break
		}
	}
	m.conf.Servers = nil
	m.mu.Unlock()
	for _, s := range servers {
		m.cl.LogoutServer(s)
	}
	m.cl.setSession(Server{})
	_ = m.conf.save()
}

// Unauthorized: 会话是否已过期 (UI 轮询据此弹回登录页)。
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

// SetOnUnauthorized: 注册会话过期回调 (app 层; nil 安全)。
func (m *Manager) SetOnUnauthorized(fn func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onUnauthorizedFn = fn
}

// --- 任务清单 ---------------------------------------------------------------

func (m *Manager) saveManifest() {
	// 清单可能被多线程写 (建任务 / 任务完成 / 移除) —— 串行化 + 原子改名,
	// 否则重启后任务清单整个丢掉。取快照与写盘在同一把锁里 (同 saveState)。
	m.manifestMu.Lock()
	defer m.manifestMu.Unlock()

	m.mu.Lock()
	var out []manifestEntry
	for _, id := range m.order {
		t, ok := m.tasks[id]
		if !ok {
			continue
		}
		if t.status() == "done" {
			continue // 已完成的不再登记 (断点状态文件也已清掉)
		}
		e := manifestEntry{
			ID: t.id, Name: t.name, RelPath: t.relPath,
			OutDir: filepath.Dir(t.outPath), Conns: t.conns, Stream: t.stream,
			ChunkSize: t.chunkSize,
		}
		for _, s := range t.sources {
			e.Sources = append(e.Sources, s.src.stripCredentials())
		}
		e.NameMap = t.nameMap
		// 各源贡献快照 (map 无序, 按 label 字母序稳定输出)
		t.statMu.Lock()
		for label, st := range t.perNode {
			e.PerNode = append(e.PerNode, NodeStatView{Label: label, Bytes: st.bytes.Load(), Segs: st.segs.Load()})
		}
		t.statMu.Unlock()
		sort.Slice(e.PerNode, func(i, j int) bool { return e.PerNode[i].Label < e.PerNode[j].Label })
		out = append(out, e)
	}
	m.mu.Unlock()

	b, _ := json.MarshalIndent(out, "", "  ")
	_ = writeFileAtomic(m.manifestPath, b)
}

// loadManifest: 恢复上次未完成的任务 (暂停态, 等待用户点「继续」)。
//
// v0.5.0 的清单不记源 —— 恢复出来的任务 sources 为空, 一续传就报
// 「所有源均不可用」, 断点续传形同虚设。v0.6.0 起清单记源 (不含凭证),
// 恢复时按服务器地址重新挂凭证。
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
		rel := e.RelPath
		if rel == "" {
			rel = e.Name
		}
		outPath := filepath.Join(e.OutDir, filepath.FromSlash(rel))
		st := loadState(outPath)
		var size int64
		var done int64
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
		t := m.newTask(id, e.Name, rel, outPath, e.Conns, m.reattachSources(e.Sources), size, engineChunks(st))
		t.stream = e.Stream
		t.chunkSize = e.ChunkSize
		t.nameMap = e.NameMap
		if m.PinEntry() && len(t.sources) > 0 {
			t.pinHost = sourceHost(t.sources[0].src)
		}
		t.doneBytes.Store(done)
		// 恢复各源贡献统计 (来源页/分段条重启不归零)
		for _, pn := range e.PerNode {
			if pn.Label == "" {
				continue
			}
			stt := t.statFor(pn.Label)
			stt.bytes.Store(pn.Bytes)
			stt.segs.Store(pn.Segs)
		}
		t.paused = true // 恢复出来的任务不自动跑, 等用户点继续
		m.mu.Lock()
		m.tasks[id] = t
		m.order = append(m.order, id)
		m.mu.Unlock()
	}
}

// reattachSources: 给恢复出来的 afd 源重新挂上会话凭证 (按服务器地址匹配)。
func (m *Manager) reattachSources(sources []Source) []Source {
	if len(sources) == 0 {
		return nil
	}
	servers := m.loggedServers()
	out := make([]Source, 0, len(sources))
	for _, s := range sources {
		if s.Kind == "afd" {
			for _, srv := range servers {
				if strings.HasPrefix(s.URL, strings.TrimRight(srv.URL, "/")+"/") {
					s.Cookie = srv.Cookie
					s.Token = srv.Token
					break
				}
			}
		}
		out = append(out, s)
	}
	return out
}

// --- 任务 -------------------------------------------------------------------

// newTask: 建一个任务 (不启动)。
func (m *Manager) newTask(id, name, relPath, outPath string, conns int, sources []Source, size int64, chunks []chunk) *task {
	states := make([]*sourceState, 0, len(sources))
	for _, s := range sources {
		states = append(states, &sourceState{src: s, size: size})
	}
	ctx, cancel := context.WithCancel(context.Background())
	t := &task{
		id: id, name: name, relPath: relPath, outPath: outPath, conns: conns, sources: states,
		size: size, chunks: chunks, chunkSize: ChunkSize,
		created: time.Now(), perNode: map[string]*nodeStat{},
		reconGate: make(chan struct{}),
		ctx:       ctx, cancel: cancel,
	}
	return t
}

// status: 任务状态。
func (t *task) status() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.errStr != "" {
		return "error"
	}
	if t.queued {
		return "queued"
	}
	var done int64
	for i := range t.chunks {
		if t.chunks[i].done {
			done += t.chunks[i].end - t.chunks[i].start + 1
		}
	}
	if t.size > 0 && done >= t.size {
		return "done"
	}
	if t.paused {
		return "paused"
	}
	return "down"
}

// launch: 起一轮 worker (分段模式或单流模式)。
func (t *task) launch(m *Manager) {
	t.mu.Lock()
	if t.removed {
		t.mu.Unlock()
		m.releaseSlot(t)
		return
	}
	t.paused = false
	t.errStr = ""
	t.queued = false
	t.running = true
	t.gen++
	gen := t.gen
	conns := t.conns
	t.mu.Unlock()

	cl := m.client()
	var wg sync.WaitGroup
	for w := 0; w < conns; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if t.stream {
				t.streamWorker(m, cl, gen)
				return
			}
			t.worker(m, cl, gen)
		}()
	}
	go func() {
		wg.Wait()
		t.mu.Lock()
		t.running = false
		resume := t.resumeReq && !t.removed
		if resume {
			t.resumeReq = false
		}
		t.mu.Unlock()
		if resume {
			// 暂停后马上点了继续 → 直接接上新一轮 (槽位不还)
			t.launch(m)
			return
		}
		m.releaseSlot(t)
	}()
}

// runWorker: 统一入口 (留作扩展点)。
func (m *Manager) concurrencyLimit() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.concurrencyLimitLocked()
}

func (m *Manager) concurrencyLimitLocked() int {
	if m.conf.MaxConcurrent <= 0 {
		return 999 // 不限
	}
	return m.conf.MaxConcurrent
}

// acquireSlot: 拿一个并发槽位 (拿不到就排队)。
func (m *Manager) acquireSlot(t *task) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active >= m.concurrencyLimitLocked() {
		return false
	}
	m.active++
	t.slotHeld = true
	return true
}

// releaseSlot: 归还槽位并给排队任务让位。
func (m *Manager) releaseSlot(t *task) {
	m.mu.Lock()
	if t.slotHeld {
		t.slotHeld = false
		m.active--
	}
	m.mu.Unlock()
	m.pump()
}

// pump: 队列里等着的任务, 有槽位就起。
func (m *Manager) pump() {
	for {
		m.mu.Lock()
		if len(m.pending) == 0 || m.active >= m.concurrencyLimitLocked() {
			m.mu.Unlock()
			return
		}
		id := m.pending[0]
		m.pending = m.pending[1:]
		t := m.tasks[id]
		if t == nil {
			m.mu.Unlock()
			continue
		}
		m.active++
		t.slotHeld = true
		m.mu.Unlock()

		t.mu.Lock()
		if t.removed {
			t.mu.Unlock()
			m.releaseSlot(t)
			continue
		}
		t.queued = false
		t.mu.Unlock()
		t.launch(m)
	}
}

// requestStart: 请求启动一个任务 (新建 / 继续)。拿不到槽位就排队。
func (m *Manager) requestStart(t *task) {
	t.mu.Lock()
	if t.removed {
		t.mu.Unlock()
		return
	}
	if t.running {
		// 上一轮 worker 还没收工 → 记一笔, 由它退出时接上
		t.resumeReq = true
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()

	// 先从排队队列里摘掉自己 (避免排到队后又被手动启动 → 起两轮 worker)
	m.mu.Lock()
	for i, pid := range m.pending {
		if pid == t.id {
			m.pending = append(m.pending[:i], m.pending[i+1:]...)
			break
		}
	}
	m.mu.Unlock()

	if !m.acquireSlot(t) {
		m.mu.Lock()
		found := false
		for _, id := range m.pending {
			if id == t.id {
				found = true
				break
			}
		}
		if !found {
			m.pending = append(m.pending, t.id)
		}
		m.mu.Unlock()
		t.mu.Lock()
		t.queued = true
		t.paused = true
		t.mu.Unlock()
		return
	}
	t.launch(m)
}

// createTask: 登记任务并启动。
func (m *Manager) createTask(name, relPath string, sources []Source, outDir string, conns int, size int64, stream bool) (string, error) {
	if conns < 1 {
		conns = 1
	}
	if stream {
		conns = 1 // 单流模式只能一个连接
	}
	outDir = m.resolveOutDir(outDir)
	rel := relPath
	if rel == "" {
		rel = name
	}
	outPath := filepath.Join(outDir, filepath.FromSlash(rel))

	m.mu.Lock()
	for _, t := range m.tasks {
		if t.name == name && t.outPath == outPath && t.status() != "done" {
			m.mu.Unlock()
			return "", errors.New("相同任务已在列表中")
		}
	}
	m.mu.Unlock()

	chunkSize := m.chunkSize()
	id := fmt.Sprintf("m%03d", m.counter.Add(1))
	t := m.newTask(id, name, relPath, outPath, conns, sources, size, buildChunks(size, chunkSize))
	t.stream = stream
	t.chunkSize = chunkSize
	// 302 调度目标 → 集群节点显示名 (per_node 里显示 "HK200" 而非裸域名)。
	// 失败 (旧面板/网络抖动) 就是 nil, 按原始 host 显示, 不挡下载。
	for _, s := range sources {
		if s.Kind == "afd" {
			t.nameMap = m.nodeNamesFor(s)
			break
		}
	}
	// 锁定入口节点: 302 指向其它节点时拒跟, 重试直至入口直连。
	if m.PinEntry() {
		t.pinHost = sourceHost(sources[0])
	}

	m.mu.Lock()
	m.tasks[id] = t
	m.order = append(m.order, id)
	m.mu.Unlock()
	m.saveManifest()
	t.saveState()
	m.requestStart(t)
	return id, nil
}

// StartMultiTask: 多源分段下载 —— 一个任务带多个源, 客户端把分段摊给各源并发拉。
//
// 探测阶段决定形态: 所有源都支持 Range → 分段模式; 都不支持 → 单流模式
// (服务器忽略 Range 时硬按分段写会写坏文件)。
func (m *Manager) StartMultiTask(name string, sources []Source, outDir string, conns int) (string, error) {
	return m.startMulti("", name, sources, outDir, conns)
}

// startMulti: 真正的多源任务入口 (relPath 非空 = 来自服务器文件库)。
func (m *Manager) startMulti(relPath, name string, sources []Source, outDir string, conns int) (string, error) {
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

	type probed struct {
		src     Source
		size    int64
		rangeOK bool
	}
	var ok []probed
	var lastErr error
	for _, s := range sources {
		p, err := m.cl.probeSource(context.Background(), s)
		if err != nil {
			lastErr = err
			continue
		}
		ok = append(ok, probed{src: s, size: p.size, rangeOK: p.rangeOK})
	}
	if len(ok) == 0 {
		if lastErr == nil {
			lastErr = errors.New("没有可用源")
		}
		return "", fmt.Errorf("探测文件大小失败: %v", lastErr)
	}
	size := ok[0].size
	// 各源大小必须一致 —— 尺寸不同的源供流会写坏文件, 直接剔除。
	var same []probed
	for _, p := range ok {
		if p.size == size {
			same = append(same, p)
		}
	}
	if len(same) == 0 {
		return "", fmt.Errorf("各源文件大小不一致 (%d vs %d), 无法合并下载", size, ok[1].size)
	}
	var ranged []probed
	for _, p := range same {
		if p.rangeOK {
			ranged = append(ranged, p)
		}
	}
	stream := len(ranged) == 0
	final := same
	if !stream {
		final = ranged
	}
	finalSources := make([]Source, 0, len(final))
	for _, p := range final {
		finalSources = append(finalSources, p.src)
	}
	return m.createTask(name, relPath, finalSources, outDir, conns, size, stream)
}

// StartURL: 单源直链下载 (游客可用)。
func (m *Manager) StartURL(rawURL, outDir string, conns int) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("仅支持 http(s):// 链接")
	}
	name := sanitizeFileName(filepath.Base(u.Path))
	host := u.Host
	return m.startMulti("", name, []Source{{URL: rawURL, Label: host, Kind: "url"}}, outDir, conns)
}

// Start: 已登录服务器上的文件 (下载根相对路径) → 多源任务。
func (m *Manager) Start(name, outDir string, conns int) (string, error) {
	if m.Session().Mode != "cluster" {
		return "", errors.New("未登录服务器")
	}
	rel, err := cleanRelPath(name)
	if err != nil {
		return "", err
	}
	sources, err := m.sourcesForFile(rel)
	if err != nil {
		return "", err
	}
	return m.startMulti(rel, filepath.Base(rel), sources, outDir, conns)
}

// BuildMultiSourceTask: 文件库条目 → 多源下载任务 (所有持有该文件的服务器
// 都成为源)。这是"多元下载"的主入口。
func (m *Manager) BuildMultiSourceTask(relPath, outDir string, conns int) (string, error) {
	rel, err := cleanRelPath(relPath)
	if err != nil {
		return "", err
	}
	sources, err := m.sourcesForFile(rel)
	if err != nil {
		return "", err
	}
	return m.startMulti(rel, filepath.Base(rel), sources, outDir, conns)
}

// ListFiles: 列出已登录服务器下载根文件 (未登录报错)。
func (m *Manager) ListFiles() ([]FileEntry, error) {
	if m.Session().Mode != "cluster" {
		return nil, errors.New("未登录服务器")
	}
	files, _, err := m.cl.listFiles("")
	if err != nil {
		var he *HTTPError
		if errors.As(err, &he) && he.Code == http.StatusUnauthorized {
			m.markUnauthorized()
		}
	}
	return files, err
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
		if n.ID == "__bt_peers__" {
			continue // 面板伪条目: BT 对端聚合, 非真实成员
		}
		out = append(out, NodeView{Name: n.Name, Addr: n.Addr, Status: n.Status, ID: n.ID, IsLocal: false})
	}
	return out, nil
}

// NodeView: 服务器自报的集群成员 (登录态节点页)。
type NodeView struct {
	Name    string `json:"name"`
	Addr    string `json:"addr"`
	Status  string `json:"status"`
	ID      string `json:"id"`
	IsLocal bool   `json:"is_local"`
}

// nodeNamesFor: 面板 /api/cluster/nodes → "302 调度目标 host → 节点显示名"。
//
// 调度 Location 的 host = 成员 gossip tags.tracker_url 去掉 /announce
// (服务端 memberPanelBase); tracker_url 缺失时回落 https://<addr> —
// 两个 host 都映射。5 分钟缓存; 拉取失败返回 nil (调用方按原始 host
// 显示, 不影响下载)。仅对 afd 源有意义。
func (m *Manager) nodeNamesFor(src Source) map[string]string {
	srv := m.serverForSource(src)
	if srv.URL == "" {
		return nil
	}
	m.nodeNameMu.Lock()
	if m.nodeNameCache != nil {
		if e, ok := m.nodeNameCache[srv.URL]; ok && time.Since(e.at) < 5*time.Minute {
			m.nodeNameMu.Unlock()
			return e.names
		}
	}
	m.nodeNameMu.Unlock()

	var nodes []struct {
		Name string `json:"name"`
		Addr string `json:"addr"`
		Tags struct {
			TrackerURL string `json:"tracker_url"`
		} `json:"tags"`
	}
	if err := m.cl.panelGetWith(srv, "/api/cluster/nodes", &nodes); err != nil {
		return nil // 端点不在/旧版面板/未授权 —— 名字解析是纯增益, 不挡下载
	}
	names := make(map[string]string, len(nodes)*2)
	for _, n := range nodes {
		if n.Name == "" {
			continue
		}
		if tu := n.Tags.TrackerURL; tu != "" {
			if u, err := url.Parse(tu); err == nil && u.Host != "" {
				names[u.Host] = n.Name
			}
		}
		if n.Addr != "" {
			names[n.Addr] = n.Name
		}
	}
	if len(names) == 0 {
		return nil
	}
	m.nodeNameMu.Lock()
	if m.nodeNameCache == nil {
		m.nodeNameCache = map[string]*nodeNamesEntry{}
	}
	m.nodeNameCache[srv.URL] = &nodeNamesEntry{names: names, at: time.Now()}
	m.nodeNameMu.Unlock()
	return names
}

// serverForSource: 按源 URL 前缀匹配已登录服务器 (afd 源的 URL 就是
// "服务器地址 + /api/files/download?name=..." 拼出来的)。
func (m *Manager) serverForSource(src Source) Server {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.conf.Servers {
		base := strings.TrimRight(s.URL, "/")
		if s.Cookie == "" && s.Token == "" {
			continue
		}
		if src.URL == s.URL || strings.HasPrefix(src.URL, base+"/") {
			return s
		}
	}
	return Server{}
}

// Pause / Resume / Remove / States -----------------------------------------

func (m *Manager) task(id string) *task {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tasks[id]
}

// Pause: 暂停任务 (worker 退出, 并发槽位归还)。
func (m *Manager) Pause(id string) {
	t := m.task(id)
	if t == nil {
		return
	}
	t.mu.Lock()
	t.paused = true
	t.queued = false
	t.resumeReq = false
	t.mu.Unlock()
	m.mu.Lock()
	for i, pid := range m.pending {
		if pid == id {
			m.pending = append(m.pending[:i], m.pending[i+1:]...)
			break
		}
	}
	m.mu.Unlock()
}

// Resume: 继续 (error 态清错重启)。
func (m *Manager) Resume(id string) {
	t := m.task(id)
	if t == nil {
		return
	}
	if t.status() == "done" {
		return // 已完成的不再重跑
	}
	t.mu.Lock()
	t.errStr = ""
	t.mu.Unlock()
	m.requestStart(t)
}

// Remove: 移除任务与断点状态 (磁盘文件保留)。
func (m *Manager) Remove(id string) {
	m.mu.Lock()
	t := m.tasks[id]
	if t != nil {
		for i, oid := range m.order {
			if oid == id {
				m.order = append(m.order[:i], m.order[i+1:]...)
				break
			}
		}
	}
	m.mu.Unlock()
	if t == nil {
		return
	}
	t.mu.Lock()
	t.removed = true
	t.paused = true
	t.resumeReq = false
	t.mu.Unlock()
	t.cancel()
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
		if t := m.tasks[id]; t != nil {
			tasks = append(tasks, t)
		}
	}
	m.mu.Unlock()

	now := time.Now()
	out := make([]TaskView, 0, len(tasks))
	for _, t := range tasks {
		st := t.status()
		done := t.doneBytes.Load()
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
		speed := t.speed
		errStr := t.errStr
		outPath := t.outPath
		created := t.created
		conns := t.conns
		proto := "HTTP 直链"
		var srcList []string
		for _, s := range t.sources {
			lbl := s.src.Label
			if lbl == "" {
				lbl = s.src.URL
			}
			srcList = append(srcList, lbl)
		}
		if len(t.sources) > 1 {
			proto = "多源下载"
		}
		if t.stream {
			proto = "单流下载"
		}
		chunks := make([]ChunkView, len(t.chunks))
		for i, ch := range t.chunks {
			chunks[i] = ChunkView{Start: ch.start, End: ch.end, Done: ch.done, By: ch.by}
		}
		t.mu.Unlock()

		t.statMu.Lock()
		var per []NodeStatView
		for label, s := range t.perNode {
			per = append(per, NodeStatView{Label: label, Bytes: s.bytes.Load(), Segs: s.segs.Load()})
		}
		t.statMu.Unlock()
		sort.Slice(per, func(i, j int) bool { return per[i].Label < per[j].Label })

		// 各源健康度 (UI 显示"降级中/已停用" + 实测吞吐)
		var health []SourceHealthView
		for _, s := range t.sources {
			lbl := s.src.Label
			if lbl == "" {
				lbl = s.src.URL
			}
			health = append(health, SourceHealthView{
				Label: lbl, Bytes: s.bytes.Load(), Segs: s.segs.Load(),
				Fails: s.fails.Load(), Down: s.down.Load(),
				Speed: float64(s.speed.Load()) / 1e6,
			})
		}

		src := ""
		if len(srcList) > 0 {
			src = srcList[0]
		}
		out = append(out, TaskView{
			ID: t.id, Name: t.name, Proto: proto, Source: src, Path: outPath,
			Created: created.Format("01-02 15:04"), Status: st, Error: errStr,
			Size: t.size, Done: done, Speed: speed, Conns: conns,
			PerNode: per, Chunks: chunks, Sources: srcList, Health: health,
		})
	}
	return out
}
