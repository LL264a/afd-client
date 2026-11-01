// Package engine: AFD 客户端下载引擎 — 多节点 302 调度分段拉取。
//
// 对接 AFD 面板 (v3.19.77+) 的多节点下载直链: 每个新 HTTP 连接被轮询
// 指到"持有该文件的节点"。引擎把文件切 8MB 段, 每段独立走一次调度,
// 聚合多节点带宽; 逐段记录供流节点 (分块网格着色数据源)。
// 纯 Go 标准库; 302 跨 host 时 net/http 自动剥 Authorization,
// 目标节点用调度器签发的 xauth (URL 内) 鉴权 — 恰好契合。
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

const (
	ChunkSize     = int64(8 << 20) // 8MB/段
	MaxChunkRetry = 6
	stateSuffix   = ".afdstate.json"
)

// NodeConf: 一个 AFD 节点 (面板地址 + API token)。
type NodeConf struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Token string `json:"token"`
}

// Config: 客户端配置 (节点清单)。
type Config struct {
	Nodes []NodeConf `json:"nodes"`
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
func LoadConfig() (*Config, error) {
	p := ConfigPath()
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("读取配置 %s 失败: %w", p, err)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("解析配置 %s: %w", p, err)
	}
	if len(c.Nodes) == 0 {
		return nil, fmt.Errorf("配置 %s 未定义任何节点", p)
	}
	return &c, nil
}

// FileEntry: 下载根文件条目。
type FileEntry struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	IsDir   bool   `json:"is_dir"`
	ModTime string `json:"mod_time"`
}

// NodeView: 节点探测结果。
type NodeView struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Online  bool   `json:"online"`
	Version string `json:"version"`
}

// ChunkView: 分块状态 (分块网格数据源; By = 供流节点标签)。
type ChunkView struct {
	Start int64  `json:"start"`
	End   int64  `json:"end"`
	Done  bool   `json:"done"`
	By    string `json:"by"`
}

// NodeStatView: 单节点供流统计。
type NodeStatView struct {
	Label string `json:"label"`
	Bytes int64  `json:"bytes"`
	Segs  int64  `json:"segs"`
}

// TaskView: 任务快照 (UI 数据源)。
type TaskView struct {
	ID      string         `json:"id"`
	Name    string         `json:"name"`
	Proto   string         `json:"proto"`
	Path    string         `json:"path"`
	Created string         `json:"created"`
	Status  string         `json:"status"` // down | paused | done | error
	Error   string         `json:"error,omitempty"`
	Size    int64          `json:"size"`
	Done    int64          `json:"done"`
	Speed   float64        `json:"speed"` // MB/s
	Conns   int            `json:"conns"`
	PerNode []NodeStatView `json:"per_node"`
	Chunks  []ChunkView    `json:"chunks"`
}

// --- HTTP 客户端 -----------------------------------------------------------

type innerClient struct {
	conf  *Config
	http  *http.Client
	hosts map[string]string
}

func newInnerClient(conf *Config) *innerClient {
	c := &innerClient{conf: conf, hosts: map[string]string{}}
	for _, n := range conf.Nodes {
		if u, err := url.Parse(n.URL); err == nil {
			c.hosts[u.Host] = n.Name
		}
	}
	c.http = &http.Client{}
	return c
}

func (c *innerClient) nodeByName(name string) (NodeConf, error) {
	for _, n := range c.conf.Nodes {
		if strings.EqualFold(n.Name, name) {
			return n, nil
		}
	}
	if len(c.conf.Nodes) > 0 {
		return c.conf.Nodes[0], nil
	}
	return NodeConf{}, errors.New("无可用节点")
}

func (c *innerClient) label(host string) string {
	if n, ok := c.hosts[host]; ok {
		return n
	}
	return host
}

// Client: AFD 面板 HTTP 客户端 (list / probe / chunk 拉取)。
type Client struct {
	inner *innerClient
}

// NewClient: 创建引擎 HTTP 客户端。
func NewClient(conf *Config) *Client { return &Client{inner: newInnerClient(conf)} }

// ListFiles: 列出节点下载根文件。
func (c *Client) ListFiles(n NodeConf, sub string) ([]FileEntry, error) {
	u := strings.TrimRight(n.URL, "/") + "/api/files?path=" + url.QueryEscape(sub)
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+n.Token)
	resp, err := c.inner.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var out []FileEntry
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// ProbeSize: HEAD 经调度端点探总大小 (302 自动跟随)。
func (c *Client) ProbeSize(n NodeConf, name string) (int64, error) {
	u := strings.TrimRight(n.URL, "/") + "/api/files/download?name=" + url.QueryEscape(name)
	req, _ := http.NewRequest(http.MethodHead, u, nil)
	req.Header.Set("Authorization", "Bearer "+n.Token)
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

// NodeVersion: 探测节点面板版本 (/api/version)。
func (c *Client) NodeVersion(n NodeConf) (string, error) {
	u := strings.TrimRight(n.URL, "/") + "/api/version"
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+n.Token)
	resp, err := c.inner.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var v struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(b, &v) == nil && v.Version != "" {
		return v.Version, nil
	}
	return strings.TrimSpace(string(b)), nil
}

func (c *Client) fetchChunk(n NodeConf, name string, start, end int64) ([]byte, string, error) {
	u := strings.TrimRight(n.URL, "/") + "/api/files/download?name=" + url.QueryEscape(name)
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+n.Token)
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

type task struct {
	id       string
	name     string
	outPath  string
	conns    int
	entry    NodeConf
	size     int64
	created  time.Time
	mu       sync.Mutex
	chunks   []chunk
	paused   bool
	errStr   string
	speed    float64 // MB/s EMA
	lastDone int64
	lastT    time.Time
	started  bool

	doneBytes atomic.Int64
	perNode   map[string]*nodeStat
	statMu    sync.Mutex
	workers   sync.WaitGroup
	cancel    chan struct{}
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

// --- Manager ---------------------------------------------------------------

// Manager: 管理全部下载任务 (生命周期 / 断点 / 统计)。
type Manager struct {
	conf         *Config
	cl           *Client
	mu           sync.Mutex
	tasks        map[string]*task
	order        []string
	counter      atomic.Int64
	manifestPath string
}

type manifestEntry struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	OutDir string `json:"out_dir"`
	Conns int    `json:"conns"`
}

// NewManager: 创建任务管理器 (加载配置 + 恢复任务清单)。
func NewManager() (*Manager, error) {
	conf, err := LoadConfig()
	if err != nil {
		return nil, err
	}
	m := &Manager{
		conf: conf, cl: NewClient(conf), tasks: map[string]*task{},
		manifestPath: filepath.Join(filepath.Dir(ConfigPath()), "afd-client-tasks.json"),
	}
	m.loadManifest()
	return m, nil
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
		t := &task{
			id: id, name: e.Name, outPath: outPath, conns: e.Conns,
			entry: NodeConf{Name: m.conf.Nodes[0].Name, URL: m.conf.Nodes[0].URL, Token: m.conf.Nodes[0].Token},
			size:  size, chunks: engineChunks(st), created: time.Now(),
			perNode: map[string]*nodeStat{}, cancel: make(chan struct{}),
		}
		t.doneBytes.Store(done)
		t.mu.Lock()
		t.paused = true // 启动恢复的任务默认暂停, 用户手动继续
		t.mu.Unlock()
		m.tasks[id] = t
		m.order = append(m.order, id)
	}
}

// Nodes: 并发探测全部节点。
func (m *Manager) Nodes() []NodeView {
	out := make([]NodeView, len(m.conf.Nodes))
	var wg sync.WaitGroup
	for i, n := range m.conf.Nodes {
		wg.Add(1)
		go func(i int, n NodeConf) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			type r struct {
				v   string
				err error
			}
			ch := make(chan r, 1)
			go func() {
				v, err := m.cl.NodeVersion(n)
				ch <- r{v, err}
			}()
			select {
			case r := <-ch:
				out[i] = NodeView{Name: n.Name, URL: n.URL, Online: r.err == nil, Version: r.v}
			case <-ctx.Done():
				out[i] = NodeView{Name: n.Name, URL: n.URL, Online: false, Version: "超时"}
			}
		}(i, n)
	}
	wg.Wait()
	return out
}

// ListFiles: 列出指定节点 (默认第一个) 下载根文件。
func (m *Manager) ListFiles(nodeName string) ([]FileEntry, error) {
	files, err := m.cl.ListFiles(nodeByName(m.conf, nodeName), "")
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, err
}

// Start: 创建并启动多源分段下载任务。outDir 为空时用当前目录。
func (m *Manager) Start(name, outDir string, conns int) (string, error) {
	if conns < 1 {
		conns = 1
	}
	name = strings.TrimSpace(name)
	if name == "" || filepath.IsAbs(name) {
		return "", errors.New("name 必须是下载根相对路径")
	}
	entry := nodeByName(m.conf, "")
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

	size, err := m.cl.ProbeSize(entry, name)
	if err != nil {
		return "", fmt.Errorf("探测文件大小失败: %w", err)
	}
	id := fmt.Sprintf("t%03d", m.counter.Add(1))
	t := &task{
		id: id, name: name, outPath: outPath, conns: conns, entry: entry,
		size: size, chunks: buildChunks(size), created: time.Now(),
		perNode: map[string]*nodeStat{}, cancel: make(chan struct{}),
	}
	var done int64
	for i := range t.chunks {
		if t.chunks[i].done {
			done += t.chunks[i].end - t.chunks[i].start + 1
		}
	}
	t.doneBytes.Store(done)
	t.lastDone = done
	t.lastT = time.Now()

	m.mu.Lock()
	m.tasks[id] = t
	m.order = append(m.order, id)
	m.mu.Unlock()
	m.saveManifest()
	t.saveState()

	if done < size {
		t.startWorkers(m)
	}
	return id, nil
}

func (t *task) startWorkers(m *Manager) {
	t.mu.Lock()
	if t.paused {
		t.paused = false
	}
	if t.started {
		t.mu.Unlock()
		return
	}
	t.started = true
	t.mu.Unlock()
	m.mu.Lock()
	cl := m.cl
	m.mu.Unlock()
	for w := 0; w < t.conns; w++ {
		t.workers.Add(1)
		go t.worker(cl, w)
	}
	go func() {
		t.workers.Wait()
		t.mu.Lock()
		t.started = false // 允许后续 Resume 重新孵化 worker
		t.mu.Unlock()
		select {
		case <-t.cancel:
			return
		default:
		}
		if t.status() == "down" { // 全部段完成
			t.mu.Lock()
			t.paused = true
			t.mu.Unlock()
		}
		m.saveManifest()
	}()
}

func (t *task) worker(cl *Client, w int) {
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
			return // 全部完成或在途
		}
		t.mu.Lock()
		ch := t.chunks[idx]
		t.mu.Unlock()
		var lastErr error
		for attempt := 0; attempt < MaxChunkRetry; attempt++ {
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
			data, host, err := cl.fetchChunk(t.entry, t.name, ch.start, ch.end)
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
						label := cl.inner.label(host)
						st := t.statFor(label)
						st.bytes.Add(int64(len(data)))
						st.segs.Add(1)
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
			}
			time.Sleep(time.Duration(attempt+1) * time.Second)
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

// Pause: 暂停 (在途分段完成后停止取新段)。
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

// Resume: 继续下载 (error 态清除错误后重启 worker)。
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

// Remove: 移除任务记录与断点状态 (磁盘文件保留)。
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

// States: 全部任务快照 (UI 数据源)。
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
		t.mu.Unlock()

		var doneCount int64
		for _, cv := range chunks {
			if cv.Done {
				doneCount++
			}
		}
		_ = doneCount

		out = append(out, TaskView{
			ID: t.id, Name: t.name, Proto: "HTTP 多源", Path: outPath,
			Created: created.Format("01-02 15:04"), Status: st, Error: errStr,
			Size: t.size, Done: done, Speed: speed, Conns: conns,
			PerNode: per, Chunks: chunks,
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

func loadEngineState(outPath string, conns int, wantSize int64) engineState {
	if wantSize <= 0 {
		// 启动恢复: 大小未知, 从已有状态文件推导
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

// engineChunks: engineState → 内部 chunk 切片 (启动恢复用)。
func engineChunks(st engineState) []chunk {
	out := make([]chunk, len(st.Chunks))
	for i, c := range st.Chunks {
		out[i] = chunk{start: c.Start, end: c.End, done: c.Done, by: c.By}
	}
	return out
}

// nodeByName: 按名取节点 (默认第一个)。
func nodeByName(conf *Config, name string) NodeConf {
	for _, n := range conf.Nodes {
		if strings.EqualFold(n.Name, name) {
			return n
		}
	}
	return conf.Nodes[0]
}
