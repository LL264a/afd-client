// afd-client — AFD 面板的命令行客户端 (v0.1.0)。
//
// 面板 (afd.ll264a.xin / .xyz) 的下载直链是多节点 302 调度器 (v3.19.77):
// 每个新 HTTP 连接被轮询指到"持有该文件的节点"。本客户端把一个文件切成
// 多段并发拉取, 每段独立走一次调度 — 天然从多台节点同时供流, 并实时
// 统计"每个节点供了多少字节"。
//
// 用法:
//
//	afd-client nodes                     探测所有节点 (版本/连通)
//	afd-client list  [-node 名]          列出下载根文件
//	afd-client get   <文件名> [-o 输出]  多源分段下载 (断点续传)
//	                          [-c 连接数] [--sha256] [-node 入口节点]
//
// 配置: %USERPROFILE%\.afd-client.json (0600):
//
//	{ "nodes": [ {"name":"SZ","url":"https://afd.ll264a.xin","token":"..."},
//	             {"name":"HK","url":"https://afd.ll264a.xyz","token":"..."} ] }
//
// 纯 Go 标准库实现, 无第三方依赖。
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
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
	appVersion    = "afd-client v0.1.0"
	chunkSize     = int64(8 << 20) // 8MB/段 — 段粒度决定多源均衡度
	maxChunkRetry = 6
	stateSuffix   = ".afdstate.json"
)

// NodeConf: 一个 AFD 节点 (面板地址 + API token)。
type NodeConf struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Token string `json:"token"`
}

// ClientConf: 客户端配置 (节点清单)。
type ClientConf struct {
	Nodes []NodeConf `json:"nodes"`
}

type client struct {
	conf  ClientConf
	http  *http.Client
	hosts map[string]string // host -> 节点名 (统计归属)
}

func main() {
	fmt.Fprintf(os.Stderr, "%s\n", appVersion)
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	conf, confPath, err := loadConf()
	if err != nil {
		fatal(err)
	}
	cl := newClient(conf)

	switch os.Args[1] {
	case "nodes":
		cmdNodes(cl)
	case "list":
		fs := flag.NewFlagSet("list", flag.ExitOnError)
		node := fs.String("node", "", "节点名 (默认第一个)")
		_ = fs.Parse(os.Args[2:])
		cmdList(cl, *node)
	case "get":
		fs := flag.NewFlagSet("get", flag.ExitOnError)
		out := fs.String("o", "", "输出路径 (默认当前目录/文件名)")
		conns := fs.Int("c", 8, "并发连接数")
		verify := fs.Bool("sha256", false, "下载完成后本地重算 SHA-256 并打印")
		node := fs.String("node", "", "入口节点名 (默认第一个)")
		_ = fs.Parse(os.Args[2:])
		if fs.NArg() < 1 {
			usage()
			os.Exit(2)
		}
		cmdGet(cl, confPath, *node, fs.Arg(0), *out, *conns, *verify)
	case "version":
		// 开头已打印
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "用法: afd-client <nodes|list|get> [参数]")
	fmt.Fprintln(os.Stderr, "  nodes            探测所有节点")
	fmt.Fprintln(os.Stderr, "  list  [-node 名] 列出下载根文件")
	fmt.Fprintln(os.Stderr, "  get   <文件名>  [-o 输出] [-c 连接数] [--sha256] 多源分段下载")
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "\n错误:", err)
	os.Exit(1)
}

// --- 配置 -----------------------------------------------------------------

func confPath() string {
	if p := os.Getenv("AFD_CLIENT_CONFIG"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".afd-client.json"
	}
	return filepath.Join(home, ".afd-client.json")
}

func loadConf() (ClientConf, string, error) {
	p := confPath()
	b, err := os.ReadFile(p)
	if err != nil {
		return ClientConf{}, p, fmt.Errorf("读取配置 %s 失败: %w (首次使用请先创建)", p, err)
	}
	var c ClientConf
	if err := json.Unmarshal(b, &c); err != nil {
		return ClientConf{}, p, fmt.Errorf("解析配置 %s: %w", p, err)
	}
	if len(c.Nodes) == 0 {
		return ClientConf{}, p, fmt.Errorf("配置 %s 未定义任何节点", p)
	}
	return c, p, nil
}

func newClient(conf ClientConf) *client {
	cl := &client{conf: conf, hosts: map[string]string{}}
	for _, n := range conf.Nodes {
		if u, err := url.Parse(n.URL); err == nil {
			cl.hosts[u.Host] = n.Name
		}
	}
	cl.http = &http.Client{} // 分段下载自行控时; 302 自动跟随 (跨 host 自动剥 Authorization, 目标用 xauth)
	return cl
}

func (c *client) nodeByName(name string) (NodeConf, error) {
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

func (c *client) label(host string) string {
	if n, ok := c.hosts[host]; ok {
		return n
	}
	return host
}

// --- nodes / list ---------------------------------------------------------

func cmdNodes(c *client) {
	for _, n := range c.conf.Nodes {
		req, _ := http.NewRequest(http.MethodGet, strings.TrimRight(n.URL, "/")+"/api/version", nil)
		req.Header.Set("Authorization", "Bearer "+n.Token)
		resp, err := c.http.Do(req)
		if err != nil {
			fmt.Printf("%-4s %s  ✗ %v\n", n.Name, n.URL, err)
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		ver := extractJSONString(string(b), "version")
		fmt.Printf("%-4s %s  ✓ %s %s\n", n.Name, n.URL, resp.Status, ver)
	}
}

// extractJSONString: 极简顶层字符串字段提取 (免引依赖; version 响应形如
// {"version":"v3.19.77",...})。
func extractJSONString(body, key string) string {
	i := strings.Index(body, `"`+key+`"`)
	if i < 0 {
		return ""
	}
	rest := body[i+len(key)+1:]
	j := strings.IndexAny(rest, ":")
	if j < 0 {
		return ""
	}
	rest = strings.TrimLeft(rest[j+1:], " ")
	if !strings.HasPrefix(rest, `"`) {
		return ""
	}
	rest = rest[1:]
	if k := strings.Index(rest, `"`); k >= 0 {
		return rest[:k]
	}
	return ""
}

type fileEntry struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	IsDir   bool   `json:"is_dir"`
	ModTime string `json:"mod_time"`
}

func (c *client) listFiles(n NodeConf, sub string) ([]fileEntry, error) {
	u := strings.TrimRight(n.URL, "/") + "/api/files?path=" + url.QueryEscape(sub)
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+n.Token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var out []fileEntry
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func cmdList(c *client, nodeName string) {
	n, err := c.nodeByName(nodeName)
	if err != nil {
		fatal(err)
	}
	files, err := c.listFiles(n, "")
	if err != nil {
		fatal(err)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	for _, f := range files {
		kind := "文件"
		if f.IsDir {
			kind = "目录"
		}
		fmt.Printf("%-4s %14d  %s  %s\n", kind, f.Size, f.ModTime, f.Name)
	}
}

// --- get: 多源分段下载 ------------------------------------------------------

// chunkState: 单段状态 (断点续传)。
type chunkState struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	Done  bool  `json:"done"`
}

type dlState struct {
	Size   int64        `json:"size"`
	Chunks []chunkState `json:"chunks"`
}

// nodeStat: 单节点供流统计。
type nodeStat struct {
	bytes atomic.Int64
	segs  atomic.Int64
}

func cmdGet(c *client, confPath, nodeName, name, out string, conns int, verify bool) {
	if conns < 1 {
		conns = 1
	}
	entry, err := c.nodeByName(nodeName)
	if err != nil {
		fatal(err)
	}
	if out == "" {
		out = filepath.Base(name)
	}
	if filepath.IsAbs(name) {
		fatal(errors.New("name 必须是下载根相对路径"))
	}

	total, err := probeSize(c, entry, name)
	if err != nil {
		fatal(fmt.Errorf("探测文件大小失败: %w", err))
	}
	fmt.Printf("目标: %s (%d 字节, %.1f MB)  入口=%s  并发=%d\n",
		name, total, float64(total)/(1<<20), entry.Name, conns)

	state := loadState(out, total)
	stPath := out + stateSuffix
	var doneBytes atomic.Int64
	for i := range state.Chunks {
		if state.Chunks[i].Done {
			doneBytes.Add(state.Chunks[i].End - state.Chunks[i].Start + 1)
		}
	}
	if doneBytes.Load() > 0 {
		fmt.Printf("断点续传: 已完成 %.1f%%\n", float64(doneBytes.Load())/float64(total)*100)
	}

	f, err := os.OpenFile(out, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(total); err != nil {
		fatal(err)
	}

	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		next     atomic.Int64
		fatalErr atomic.Value // error
		statMu   sync.Mutex
		stats    = map[string]*nodeStat{}
	)
	nodeStatFor := func(host string) *nodeStat {
		statMu.Lock()
		defer statMu.Unlock()
		label := c.label(host)
		st, ok := stats[label]
		if !ok {
			st = &nodeStat{}
			stats[label] = st
		}
		return st
	}
	saveState := func() {
		mu.Lock()
		defer mu.Unlock()
		b, _ := json.Marshal(state)
		_ = os.WriteFile(stPath, b, 0o644)
	}
	totalChunks := int64(len(state.Chunks))

	stop := make(chan struct{})
	progressDone := make(chan struct{})
	go progressLoop(stop, progressDone, &doneBytes, total, stats, &statMu)

	for w := 0; w < conns; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if fatalErr.Load() != nil {
					return
				}
				idx := next.Add(1) - 1
				if idx >= totalChunks {
					return
				}
				ch := &state.Chunks[idx]
				if ch.Done {
					continue
				}
				var lastErr error
				for attempt := 0; attempt < maxChunkRetry; attempt++ {
					if fatalErr.Load() != nil {
						return
					}
					data, host, err := c.fetchChunk(entry, name, ch.Start, ch.End)
					if err == nil && int64(len(data)) == ch.End-ch.Start+1 {
						if _, werr := f.WriteAt(data, ch.Start); werr == nil {
							st := nodeStatFor(host)
							st.bytes.Add(int64(len(data)))
							st.segs.Add(1)
							doneBytes.Add(int64(len(data)))
							mu.Lock()
							ch.Done = true
							mu.Unlock()
							if idx%8 == 0 {
								saveState()
							}
							break
						} else {
							lastErr = werr
						}
					} else {
						lastErr = err
						if err == nil {
							lastErr = fmt.Errorf("短读 %d/%d", len(data), ch.End-ch.Start+1)
						}
					}
					time.Sleep(time.Duration(attempt+1) * time.Second)
				}
				if lastErr != nil {
					fatalErr.Store(fmt.Errorf("分段 [%d-%d] 重试 %d 次仍失败: %w",
						ch.Start, ch.End, maxChunkRetry, lastErr))
					return
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	<-progressDone
	saveState()

	if err, _ := fatalErr.Load().(error); err != nil {
		fatal(fmt.Errorf("%w (状态已保存, 重跑 afd-client get 即断点续传)", err))
	}
	if doneBytes.Load() != total {
		fatal(fmt.Errorf("下载不完整: %d/%d", doneBytes.Load(), total))
	}
	fmt.Println()

	// 统计汇总
	statMu.Lock()
	labels := make([]string, 0, len(stats))
	for l := range stats {
		labels = append(labels, l)
	}
	sort.Strings(labels)
	totalServed := int64(0)
	for _, l := range labels {
		st := stats[l]
		fmt.Printf("节点 %-4s 供流 %8.2f MB (%d 段)\n", l, float64(st.bytes.Load())/(1<<20), st.segs.Load())
		totalServed += st.bytes.Load()
	}
	statMu.Unlock()
	_ = totalServed

	if verify {
		fmt.Print("本地重算 SHA-256 ... ")
		h := sha256.New()
		sf, err := os.Open(out)
		if err != nil {
			fatal(err)
		}
		if _, err := io.Copy(h, sf); err != nil {
			sf.Close()
			fatal(err)
		}
		sf.Close()
		fmt.Println(hex.EncodeToString(h.Sum(nil)))
	}
	fmt.Printf("完成: %s\n", out)
}

// fetchChunk: 拉一个分段 — 每次都请求**调度入口** (新请求 → 新 302 →
// 可能落到不同节点), 跟随重定向后按最终 host 归属统计。
func (c *client) fetchChunk(n NodeConf, name string, start, end int64) ([]byte, string, error) {
	u := strings.TrimRight(n.URL, "/") + "/api/files/download?name=" + url.QueryEscape(name)
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+n.Token)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	resp, err := c.http.Do(req)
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
	data := make([]byte, 0, want)
	rd := io.LimitReader(resp.Body, want)
	got, err := io.ReadFull(rd, data[:0])
	_ = got
	buf := make([]byte, want)
	nr, err := io.ReadFull(resp.Body, buf)
	if err != nil && err != io.ErrUnexpectedEOF {
		return nil, finalHost, err
	}
	return buf[:nr], finalHost, nil
}

func probeSize(c *client, n NodeConf, name string) (int64, error) {
	u := strings.TrimRight(n.URL, "/") + "/api/files/download?name=" + url.QueryEscape(name)
	req, _ := http.NewRequest(http.MethodHead, u, nil)
	req.Header.Set("Authorization", "Bearer "+n.Token)
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return resp.ContentLength, nil
}

func loadState(out string, total int64) dlState {
	st := dlState{}
	b, err := os.ReadFile(out + stateSuffix)
	if err != nil {
		return buildState(total)
	}
	if json.Unmarshal(b, &st) != nil || st.Size != total || len(st.Chunks) == 0 {
		return buildState(total)
	}
	return st
}

func buildState(total int64) dlState {
	var chunks []chunkState
	for start := int64(0); start < total; start += chunkSize {
		end := start + chunkSize - 1
		if end > total-1 {
			end = total - 1
		}
		chunks = append(chunks, chunkState{Start: start, End: end})
	}
	return dlState{Size: total, Chunks: chunks}
}

func progressLoop(stop <-chan struct{}, done chan struct{}, doneBytes *atomic.Int64, total int64, stats map[string]*nodeStat, mu *sync.Mutex) {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	defer close(done)
	last := int64(0)
	lastT := time.Now()
	for {
		select {
		case <-stop:
			fmt.Println()
			return
		case <-t.C:
			d := doneBytes.Load()
			speed := float64(d-last) / time.Since(lastT).Seconds()
			last, lastT = d, time.Now()
			mu.Lock()
			var parts []string
			for label, st := range stats {
				parts = append(parts, fmt.Sprintf("%s %.1fMB/%d段", label, float64(st.bytes.Load())/(1<<20), st.segs.Load()))
			}
			mu.Unlock()
			sort.Strings(parts)
			fmt.Printf("\r%6.1f%%  %6.2f MB/s  [%s]      ",
				float64(d)/float64(total)*100, speed/(1<<20), strings.Join(parts, "  "))
		}
	}
}
