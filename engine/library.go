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
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// FileEntry: 服务器文件条目 (/api/files 的单条)。
type FileEntry struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	IsDir   bool   `json:"is_dir"`
	ModTime string `json:"mod_time"`
}

// LibraryView: 文件库视图 (当前路径 + 条目 + 截断标记)。
type LibraryView struct {
	Path      string         `json:"path"`
	Entries   []LibraryEntry `json:"entries"`
	Truncated bool           `json:"truncated"`
	Total     int            `json:"total"`
}

// LibraryEntry: 文件库条目 —— 同名文件在多台服务器上存在时合并成一条。
type LibraryEntry struct {
	Name    string          `json:"name"`
	Path    string          `json:"path"` // 相对下载根的路径 (斜杠分隔)
	Size    int64           `json:"size"`
	ModTime string          `json:"mod_time"`
	IsDir   bool            `json:"is_dir"`
	Sources []LibrarySource `json:"sources"`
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
	return LibraryView{Path: relPath, Entries: out, Truncated: truncated, Total: len(out)}, nil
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

// sanitizeFileName: 把 URL 派生的名字收拾成合法文件名。
func sanitizeFileName(name string) string {
	repl := func(r rune) rune {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			return '_'
		}
		if r < 0x20 {
			return '_'
		}
		return r
	}
	out := strings.Map(repl, name)
	out = strings.TrimSpace(out)
	if out == "" || out == "." || out == ".." {
		return "download.bin"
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
