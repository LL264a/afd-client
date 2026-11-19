package engine

// library.go — 文件库: 各已登录服务器下载根 (含子目录) 的文件, 按相对路径合并。
//
// 同一相对路径的文件在多台服务器上都存在时合并成一条, Sources 列出所有
// 持有它的服务器 —— 点下载即成为该任务的多个源。

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// isInternalStateFile: 是否引擎自己的内部状态文件 (.afdstate.json)。
//
// 断点续传状态与用户文件同目录存放, 磁盘扫描/服务器列表都可能把它扫进来 ——
// 用户可见的文件库里绝不出现这种内部文件 (v0.26.0 T1 / R7)。
func isInternalStateFile(name string) bool {
	return strings.HasSuffix(name, stateSuffix)
}

// FileEntry: 服务器文件条目 (/api/files 的单条)。
type FileEntry struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	IsDir   bool   `json:"is_dir"`
	ModTime string `json:"mod_time"`
}

// LibraryView: 文件库视图 (当前路径 + 条目 + 截断标记)。
// Entries = 服务器文件; LocalEntries = 仅本地存在的文件 (两层分开展示, v0.14.3)。
type LibraryView struct {
	Path         string         `json:"path"`
	Entries      []LibraryEntry `json:"entries"`
	LocalEntries []LibraryEntry `json:"local_entries,omitempty"`
	Truncated    bool           `json:"truncated"`
	Total        int            `json:"total"`
}

// LibraryEntry: 文件库条目 —— 同名文件在多台服务器上存在时合并成一条。
type LibraryEntry struct {
	Name    string          `json:"name"`
	Path    string          `json:"path"` // 相对下载根的路径 (斜杠分隔)
	Size    int64           `json:"size"`
	ModTime string          `json:"mod_time"`
	IsDir   bool            `json:"is_dir"`
	Sources []LibrarySource `json:"sources"`

	// 本地状态感知 (v0.13.1): 已下载 → 主按钮"打开文件"; v0.13.2 全状态标注。
	Downloaded  bool    `json:"downloaded"`
	LocalOnly   bool    `json:"local_only,omitempty"` // 服务器没有、仅本地存在 (v0.14.1)
	LocalPath   string  `json:"local_path,omitempty"`
	TaskID      string  `json:"task_id,omitempty"`
	TaskStatus  string  `json:"task_status,omitempty"` // down | queued | error | paused
	TaskPct     float64 `json:"task_pct,omitempty"`
}

// LibrarySource: 文件库条目在某一台服务器上的存在。
type LibrarySource struct {
	Server string `json:"server"` // 服务器显示名 (SZ / HK / 域名)
	URL    string `json:"url"`    // base
}

// parseFileList: 解析 /api/files 的两种形态 ——
//   - 裸数组 (常规)
//   - 信封 {entries:[...], truncated:true, total:N} (超大目录截断, v3.14.0)
func parseFileList(b []byte) ([]FileEntry, bool, error) {
	var arr []FileEntry
	if err := json.Unmarshal(b, &arr); err == nil {
		return arr, false, nil
	}
	var env struct {
		Entries   []FileEntry `json:"entries"`
		Truncated bool        `json:"truncated"`
		Total     int         `json:"total"`
	}
	if err := json.Unmarshal(b, &env); err == nil && env.Entries != nil {
		return env.Entries, env.Truncated, nil
	}
	return nil, false, errors.New("无法解析文件列表")
}

// listFilesWith: 列某台服务器下载根下 (或子目录) 的文件。
func (c *Client) listFilesWith(srv Server, relPath string) ([]FileEntry, bool, error) {
	q := "/api/files"
	if relPath != "" {
		q += "?path=" + url.QueryEscape(relPath)
	}
	b, err := c.panelGetRaw(srv, q)
	if err != nil {
		return nil, false, err
	}
	files, truncated, err := parseFileList(b)
	return files, truncated, err
}

// listFiles: 用**当前会话**列文件 (面板 API 走第一台已登录服务器)。
func (c *Client) listFiles(relPath string) ([]FileEntry, bool, error) {
	return c.listFilesWith(c.session(), relPath)
}

// serverLabel: 服务器显示名 —— 取 URL 主机名去端口。
func serverLabel(base string) string {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return base
	}
	return u.Hostname()
}

// serverLabels: 为所有已登录服务器分配**唯一**显示名 (hostname 重复则补端口) ——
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
		if s.Cookie != "" || s.Token != "" {
			out = append(out, s)
		}
	}
	return out
}

// FileLibrary: 列某台 (或多台) 服务器下载根下 (或子目录) 的文件, 按相对路径合并。
//
// relPath 为空 = 下载根; 非空 = 子目录 (相对下载根, 斜杠分隔)。
func (m *Manager) FileLibrary(relPath string) (LibraryView, error) {
	servers := m.loggedServers()
	if len(servers) == 0 {
		return LibraryView{}, errors.New("未连接服务器")
	}
	relPath = strings.Trim(path.Clean("/"+strings.ReplaceAll(relPath, "\\", "/")), "/")
	labels := m.serverLabels()

	type agg struct {
		entry LibraryEntry
		bySrv map[string]bool
	}
	aggMap := map[string]*agg{}
	var order []string
	truncated := false

	for _, srv := range servers {
		files, trunc, err := m.cl.listFilesWith(srv, relPath)
		if err != nil {
			continue // 单台失败不影响其它
		}
		if trunc {
			truncated = true
		}
		label := labels[srv.URL]
		for _, f := range files {
			// 内部断点状态文件不入库 (v0.26.0 T1): 服务器上同名文件也不展示
			if isInternalStateFile(f.Name) {
				continue
			}
			p := f.Name
			if relPath != "" {
				p = relPath + "/" + f.Name
			}
			a, ok := aggMap[p]
			if !ok {
				size := f.Size
				if f.IsDir {
					size = 0
				}
				a = &agg{
					entry: LibraryEntry{Name: f.Name, Path: p, Size: size, ModTime: f.ModTime, IsDir: f.IsDir},
					bySrv: map[string]bool{},
				}
				aggMap[p] = a
				order = append(order, p)
			}
			if !a.bySrv[label] {
				a.bySrv[label] = true
				a.entry.Sources = append(a.entry.Sources, LibrarySource{Server: label, URL: srv.URL})
			}
		}
	}
	out := make([]LibraryEntry, 0, len(order))
	for _, p := range order {
		out = append(out, aggMap[p].entry)
	}
	// 目录在前, 同类按名字排
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return out[i].Name < out[j].Name
	})
	m.annotateLocalState(out)
	// 本地合并 (v0.14.3): 本地已有但服务器列表没有的文件 → 独立的
	// LocalEntries (前端分"服务器文件/本地文件"两层展示, 不混排)
	locals := m.mergeLocalOnly(out, relPath)
	return LibraryView{Path: relPath, Entries: out, LocalEntries: locals, Truncated: truncated, Total: len(out)}, nil
}

// mergeLocalOnly: 找出下载目录 (含 relPath 子目录) 里"本地存在但服务器列表
// 没列"的文件, 作为独立切片返回 (LocalOnly=true, Downloaded=true)。
func (m *Manager) mergeLocalOnly(entries []LibraryEntry, relPath string) []LibraryEntry {
	known := make(map[string]bool, len(entries))
	for _, e := range entries {
		known[e.Path] = true
	}
	dlDir := m.DownloadDir()
	sub := filepath.FromSlash(relPath)
	scanDir := dlDir
	if sub != "" {
		scanDir = filepath.Join(dlDir, sub)
	}
	var locals []LibraryEntry
	seen := map[string]bool{}

	add := func(full, rel, name string, size int64, modTime string) {
		if seen[rel] || known[rel] {
			return
		}
		seen[rel] = true
		locals = append(locals, LibraryEntry{
			Name: name, Path: rel, Size: size, ModTime: modTime,
			Downloaded: true, LocalOnly: true, LocalPath: full,
		})
	}
	// 磁盘扫描: 当前目录层级里"服务器没列"的本地文件补进来
	// (直链下载 / 服务器已删的文件都靠这里显示)
	if fis, err := os.ReadDir(scanDir); err == nil {
		for _, de := range fis {
			if de.IsDir() {
				continue
			}
			// 内部断点状态文件不进本地文件库 (v0.26.0 T1 / R7)
			if isInternalStateFile(de.Name()) {
				continue
			}
			info, err := de.Info()
			if err != nil {
				continue
			}
			rel := de.Name()
			if relPath != "" {
				rel = relPath + "/" + de.Name()
			}
			if known[rel] || seen[rel] {
				continue
			}
			full := filepath.Join(scanDir, de.Name())
			add(full, rel, de.Name(), info.Size(), info.ModTime().Format("2006-01-02 15:04"))
		}
	}
	if len(locals) == 0 {
		return nil
	}
	sort.SliceStable(locals, func(i, j int) bool {
		return locals[i].Name < locals[j].Name
	})
	return locals
}

// annotateLocalState: 给文件库条目标注本地状态 (v0.13.1; v0.13.2 扩展全状态)。
//
// IDM 逻辑: 状态是一等公民 —— 行上显示 下载完成/下载中/下载失败/排队中/已暂停,
// 操作只按状态给: 完成→打开文件, 失败→重新下载, 未下载→下载。
// 优先级: 任务 (非 done 的都算, 含失败/暂停) > 历史命中 > 磁盘同名同大小。
func (m *Manager) annotateLocalState(entries []LibraryEntry) {
	m.mu.Lock()
	type act struct {
		id, st string
		pct    float64
	}
	active := map[string]act{}
	for _, t := range m.tasks {
		t.mu.Lock()
		rel, id := t.relPath, t.id
		pct := 0.0
		if t.size > 0 {
			pct = float64(t.doneBytes.Load()) / float64(t.size) * 100
		}
		t.mu.Unlock()
		// status() 自己要拿 t.mu —— 必须在释放后再调 (Mutex 不可重入)
		if rel == "" {
			continue
		}
		if st := t.status(); st != "done" {
			if _, ok := active[rel]; !ok {
				active[rel] = act{id: id, st: st, pct: pct}
			}
		}
	}
	m.mu.Unlock()

	dlDir := m.DownloadDir()

	for i := range entries {
		e := &entries[i]
		if e.IsDir {
			continue
		}
		// 内部断点状态文件不做本地状态标注 (v0.26.0 T1)
		if isInternalStateFile(e.Name) {
			continue
		}
		// ① 同 relPath 的任务 (非 done): 下载中/排队/失败/暂停都算
		if a, ok := active[e.Path]; ok {
			e.TaskID, e.TaskStatus, e.TaskPct = a.id, a.st, a.pct
			continue
		}
		// ② 磁盘命中: 下载目录同名同大小 → 已下载
		p := filepath.Join(dlDir, filepath.FromSlash(e.Path))
		if fi, err := os.Stat(p); err == nil && fi.Size() == e.Size {
			e.Downloaded, e.LocalPath = true, p
		}
	}
}

// DeleteLocalFile: 删除本地文件 (文件库「本地文件」组的删除)。
// 路径必须在下载目录内 (防穿越); 断点状态文件一并清理。
func (m *Manager) DeleteLocalFile(full string) error {
	full = strings.TrimSpace(full)
	if full == "" {
		return errors.New("路径为空")
	}
	dlDir, err := filepath.Abs(m.DownloadDir())
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(full)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(dlDir, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("路径不在下载目录内")
	}
	if err := os.Remove(abs); err != nil {
		return err
	}
	_ = os.Remove(abs + stateSuffix) // 断点状态一并清 (没有则忽略)
	return nil
}

// SourcesFromURLs: 由历史记录的源地址重建多源列表 (凭据在引擎侧补回)。
//
// 历史只存"去凭证"的源地址 (安全 —— 历史文件会落到用户磁盘上), 但 AFD 源的
// 鉴权在 cookie/token 上, 拿历史地址直接重下必然 401。这里按地址前缀匹配
// 已登录服务器, 把会话补回去; 匹配不上 (直链源) 就按普通直链处理。
func (m *Manager) SourcesFromURLs(urls []string) []Source {
	servers := m.loggedServers()
	var out []Source
	for _, raw := range urls {
		u := strings.TrimSpace(raw)
		if u == "" {
			continue
		}
		s := Source{URL: u, Label: "外部", Kind: "url"}
		for _, srv := range servers {
			if strings.HasPrefix(u, strings.TrimRight(srv.URL, "/")+"/") {
				s.Cookie, s.Token, s.Kind = srv.Cookie, srv.Token, "afd"
				s.Label = serverLabel(srv.URL)
				break
			}
		}
		out = append(out, s)
	}
	return out
}

// RenameLocalFile: 重命名本地文件 (文件库右键「重命名」)。
//
// 校验链: 目标必须在下载目录内 (仿 DeleteLocalFile 的 Rel 校验) → 名字走
// sanitizeFileName 过滤非法字符 → 同名已存在报错。
// 断点状态文件 (.afdstate.json) 跟着一起改名 —— 否则改完名, 续传就认不出
// 断点, 只能从头再下。
func (m *Manager) RenameLocalFile(oldPath, newName string) error {
	oldPath = strings.TrimSpace(oldPath)
	if oldPath == "" {
		return errors.New("路径为空")
	}
	raw := strings.TrimSpace(newName)
	if raw == "" {
		return errors.New("新名字不能为空")
	}
	dlDir, err := filepath.Abs(m.DownloadDir())
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(oldPath)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(dlDir, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("路径不在下载目录内")
	}
	// 名字非法字符过滤 (复用 sanitizeFileName) —— 路径分隔符也在这里被
	// 换成下划线, 所以新名字一定还落在原目录里
	if raw == "." || raw == ".." {
		return errors.New("新名字无效")
	}
	clean := sanitizeFileName(raw)
	if clean == "" || clean == "." || clean == ".." {
		return errors.New("新名字无效")
	}
	dst := filepath.Join(filepath.Dir(abs), clean)
	drel, err := filepath.Rel(dlDir, dst)
	if err != nil || drel == "." || drel == ".." || strings.HasPrefix(drel, ".."+string(filepath.Separator)) {
		return errors.New("目标路径不在下载目录内")
	}
	if dst == abs {
		return errors.New("新名字与原名相同")
	}
	if _, err := os.Stat(dst); err == nil {
		return errors.New("同名文件已存在")
	}
	// v0.31.0: 活动任务占用该文件 → 拒绝改名 (旧版放行: 任务照旧路径
	// 继续写 → 改名产物成孤儿副本 + 断点错位 + 重启后从零重下旧名字)。
	// 完成态任务不拦 (文件已完封)。
	// v0.33.0 死锁修复: 旧版持 other.mu 调 other.status() —— status()
	// 内部再拿 t.mu (不可重入), 任何 RenameLocalFile 调用即永久挂死
	// (v0.30.0/v0.30.1 的 status() 陷阱同类)。改为先单独取状态再进锁。
	m.mu.Lock()
	for _, other := range m.tasks {
		st := other.status() // 只拿 t.mu, 不与 m.mu/other.mu 嵌套
		other.mu.Lock()
		samePath := strings.EqualFold(other.outPath, abs)
		other.mu.Unlock()
		if samePath && st != "done" {
			m.mu.Unlock()
			return errors.New("该文件正被下载任务使用 — 请先移除任务再改名")
		}
	}
	m.mu.Unlock()
	if err := os.Rename(abs, dst); err != nil {
		return err
	}
	// 断点状态跟着走; 挪不动就整体回滚 —— 留个孤儿状态文件比改名失败更糟
	if _, err := os.Stat(abs + stateSuffix); err == nil {
		if err := os.Rename(abs+stateSuffix, dst+stateSuffix); err != nil {
			if rerr := os.Rename(dst, abs); rerr != nil {
				return fmt.Errorf("改名成功但断点状态跟随失败: %v", err)
			}
			return fmt.Errorf("断点状态跟随失败, 已撤销改名: %v", err)
		}
	}
	return nil
}

// DeleteServerFile: 删除服务器上的文件 (POST /api/files/delete, 逐台已登录
// 服务器 best-effort)。任意一台删成功即视为成功; 全部失败返回聚合错误。
func (m *Manager) DeleteServerFile(relPath string) error {
	if m.Session().Mode != "cluster" {
		return errors.New("未登录服务器")
	}
	relPath = strings.Trim(path.Clean("/"+strings.ReplaceAll(relPath, "\\", "/")), "/")
	if relPath == "" {
		return errors.New("路径为空")
	}
	body, _ := json.Marshal(map[string]string{"path": relPath})
	servers := m.loggedServers()
	if len(servers) == 0 {
		return errors.New("未登录服务器")
	}
	var errs []string
	deleted := 0
	for _, srv := range servers {
		if _, err := m.cl.panelPostJSON(srv, "/api/files/delete", body); err != nil {
			errs = append(errs, srv.URL+": "+err.Error())
			continue
		}
		deleted++
	}
	if deleted == 0 {
		return fmt.Errorf("删除失败: %s", strings.Join(errs, "; "))
	}
	return nil
}

// sourcesForFile: 在所有已登录服务器上找同一个相对路径的文件 → 生成多源列表。
// 每个源带该服务器自己的会话凭证 (cookie + token)。
func (m *Manager) sourcesForFile(relPath string) ([]Source, error) {
	servers := m.loggedServers()
	if len(servers) == 0 {
		return nil, errors.New("未连接服务器")
	}
	relPath = strings.Trim(path.Clean("/"+strings.ReplaceAll(relPath, "\\", "/")), "/")
	if relPath == "" {
		return nil, errors.New("文件路径不能为空")
	}
	dir := path.Dir(relPath)
	if dir == "." {
		dir = ""
	}
	base := path.Base(relPath)
	labels := m.serverLabels()
	var out []Source
	for _, srv := range servers {
		files, _, err := m.cl.listFilesWith(srv, dir)
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir || f.Name != base {
				continue
			}
			out = append(out, Source{
				URL:    strings.TrimRight(srv.URL, "/") + "/api/files/download?name=" + url.QueryEscape(relPath),
				Label:  labels[srv.URL],
				Cookie: srv.Cookie,
				Token:  srv.Token,
				Kind:   "afd",
			})
			break
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("所有服务器上都没有 %s", relPath)
	}
	return out, nil
}

// winReservedNames: Windows 保留设备名 (大小写不敏感; 按文件名第一个点之前
// 的首段判断 —— "con.zip" 同样命中, 系统级无法创建)。Win11 22H2 起连
// COM0/LPT0 也保留, 一并覆盖。
var winReservedNames = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range []string{"CON", "PRN", "AUX", "NUL"} {
		m[n] = true
	}
	for i := 0; i <= 9; i++ {
		m["COM"+strconv.Itoa(i)] = true
		m["LPT"+strconv.Itoa(i)] = true
	}
	return m
}()

// sanitizeFileName: 把 URL 派生的名字收拾成合法文件名。
// v0.36.2: Windows 兼容 —— 结尾点/空格被系统静默剥掉 (创建 "name." 实际
// 落盘 "name", 与相邻文件撞名), 保留设备名 (CON/PRN/AUX/NUL/COM0-9/LPT0-9)
// 系统级无法创建; 前者剥掉、后者加 "_" 前缀绕开 (IDM 同款, 不丢用户语义)。
func sanitizeFileName(name string) string {
	repl := func(r rune) rune {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			return '_'
		}
		if r < 0x20 || r == 0x7f {
			return '_'
		}
		return r
	}
	out := strings.Map(repl, name)
	out = strings.TrimSpace(out)
	out = strings.TrimRight(out, ". ")
	if out == "" || out == "." || out == ".." {
		return "download.bin"
	}
	if winReservedNames[strings.ToUpper(strings.SplitN(out, ".", 2)[0])] {
		out = "_" + out
	}
	return out
}

// cleanRelPath: 归一化相对路径并挡住目录穿越。
func cleanRelPath(p string) (string, error) {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if p == "" {
		return "", errors.New("路径不能为空")
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") {
		return "", errors.New("必须是下载根相对路径")
	}
	c := path.Clean(p)
	if c == ".." || strings.HasPrefix(c, "../") {
		return "", errors.New("必须是下载根相对路径")
	}
	return c, nil
}
