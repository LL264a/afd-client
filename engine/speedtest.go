package engine

// speedtest.go — v0.8.9: 集群节点测速。
//
// 原理: 面板的多节点下载调度 (服务端 v3.19.77) 按连接轮询全集群 ——
// 客户端请求入口的下载端点, 要么入口自己 206 直出, 要么 302 指到某个
// 集群节点 (Location 带 30 分钟 xauth 签名)。所以:
//   - 测入口: 重试下载端点 (Range 0-0, 成本 ≈ 一次请求头) 直到 206 自答
//   - 测其它节点: 重试直到 302 的 Location 指向该节点, 拿签名直链
//     定时拉 16MB 样本, 字节/秒
// 各节点并发测量, 互相独立; 单节点失败不影响其它。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	speedTestRange   = 16 << 20         // 单次测量样本 16MB
	speedTestTimeout = 20 * time.Second // 单节点测量上限
	speedTestTries   = 24               // 调度掷骰子次数上限
	speedTestMinFile = 8 << 20          // 测速样本文件最低 8MB
)

// NodeSpeedView: 一个节点的测速结果 (UI 用)。
type NodeSpeedView struct {
	Name string  `json:"name"`
	Base string  `json:"base"`
	Self bool    `json:"self"`        // 是否入口 (当前登录的服务器)
	MBps float64 `json:"mbps"`        // 实测吞吐; <0 = 失败
	Err  string  `json:"err,omitempty"`
}

// speedTestMember: /api/cluster/nodes 的一个成员摘要。
type speedTestMember struct {
	Name string
	Base string // 面板公网 base (tracker_url 去掉 /announce)
	Self bool
}

// clusterPanelBases: 全体集群成员的面板 base。
func (m *Manager) clusterPanelBases() ([]speedTestMember, error) {
	srv := m.currentServer()
	if srv.URL == "" {
		return nil, errors.New("未登录服务器")
	}
	var nodes []struct {
		Name string `json:"name"`
		Addr string `json:"addr"`
		Tags struct {
			TrackerURL string `json:"tracker_url"`
		} `json:"tags"`
	}
	if err := m.cl.panelGetWith(srv, "/api/cluster/nodes", &nodes); err != nil {
		return nil, err
	}
	self := strings.TrimRight(srv.URL, "/")
	out := make([]speedTestMember, 0, len(nodes))
	for _, n := range nodes {
		if n.Name == "" {
			continue
		}
		base := ""
		if tu := n.Tags.TrackerURL; strings.HasPrefix(tu, "http://") || strings.HasPrefix(tu, "https://") {
			base = strings.TrimRight(strings.TrimSuffix(tu, "/announce"), "/")
		} else if n.Addr != "" {
			base = "https://" + n.Addr
		}
		if base == "" {
			continue
		}
		out = append(out, speedTestMember{Name: n.Name, Base: base, Self: strings.TrimRight(base, "/") == self})
	}
	if len(out) == 0 {
		return nil, errors.New("集群成员列表为空")
	}
	return out, nil
}

// pickSpeedTestFile: 从下载根挑最大的 ≥8MB 文件做测速样本。
func (m *Manager) pickSpeedTestFile() (string, int64, error) {
	srv := m.currentServer()
	files, _, err := m.cl.listFilesWith(srv, "")
	if err != nil {
		return "", 0, fmt.Errorf("列下载根失败: %w", err)
	}
	var best FileEntry
	for _, f := range files {
		if !f.IsDir && f.Size >= speedTestMinFile && f.Size > best.Size {
			best = f
		}
	}
	if best.Name == "" {
		return "", 0, errors.New("下载根没有 ≥8MB 的文件可作测速样本")
	}
	return best.Name, best.Size, nil
}

// speedTestOne: 测一个节点 —— 掷骰子命中 → 定时拉样本。
func (m *Manager) speedTestOne(mem speedTestMember, relPath string, fileSize int64) NodeSpeedView {
	v := NodeSpeedView{Name: mem.Name, Base: mem.Base, Self: mem.Self, MBps: -1}
	srv := m.currentServer()
	if srv.URL == "" {
		v.Err = "未登录"
		return v
	}
	dlURL := strings.TrimRight(srv.URL, "/") + "/api/files/download?name=" + url.QueryEscape(relPath)
	target := strings.TrimRight(mem.Base, "/")

	// 部分成员缺 tracker_url 时 base 是 https://<addr> 裸地址, 只能尽力。
	probe := m.cl.redirectClient("\x00disabled", nil) // pinHost 永不匹配 → 停在每个 302

	var measureURL string
	lastCode := 0
	for i := 0; i < speedTestTries; i++ {
		if i > 0 {
			// 关键: 各节点的探针循环是并发的, 而服务端轮询计数全局递增 ——
			// 节拍同步的两个探针会锁死在固定相位 (实测 SZ 永远 302 / HK
			// 永远 206, 16 连发全空)。随机抖动打散节拍。
			time.Sleep(time.Duration(rand.Int63n(90)) * time.Millisecond)
		}
		req, err := http.NewRequest(http.MethodGet, dlURL, nil)
		if err != nil {
			v.Err = err.Error()
			return v
		}
		applySourceAuth(req, Source{Cookie: srv.Cookie, Token: srv.Token, Kind: "afd"})
		req.Header.Set("Range", "bytes=0-0")
		resp, err := probe.Do(req)
		if err != nil {
			v.Err = err.Error()
			return v
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64))
		resp.Body.Close()
		lastCode = resp.StatusCode
		if resp.StatusCode == http.StatusFound {
			loc := resp.Header.Get("Location")
			if u, perr := url.Parse(loc); perr == nil && strings.TrimRight(baseOf(u), "/") == target {
				measureURL = loc
				break
			}
			continue
		}
		if resp.StatusCode == http.StatusPartialContent && mem.Self {
			measureURL = dlURL // 入口自答
			break
		}
	}
	if measureURL == "" {
		v.Err = fmt.Sprintf("调度掷骰 %d 次未命中该节点 (最后 HTTP %d)", speedTestTries, lastCode)
		return v
	}

	// 定时测量: 拉样本, 字节/秒
	mc := m.cl.dl
	if mem.Self {
		mc = m.cl.redirectClient(target, nil) // 入口测量必须钉在入口上, 别被 302 指去别的节点
	}
	want := int64(speedTestRange)
	if fileSize > 0 && fileSize < want {
		want = fileSize
	}
	start := time.Now()
	got := int64(-1)
	for i := 0; i < 6; i++ {
		req, err := http.NewRequest(http.MethodGet, measureURL, nil)
		if err != nil {
			v.Err = err.Error()
			return v
		}
		if mem.Self {
			applySourceAuth(req, Source{Cookie: srv.Cookie, Token: srv.Token, Kind: "afd"})
		}
		ctx, cancel := context.WithTimeout(context.Background(), speedTestTimeout)
		req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", want-1))
		resp, err := mc.Do(req.WithContext(ctx))
		if err != nil {
			cancel()
			continue
		}
		if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64))
			resp.Body.Close()
			cancel()
			continue
		}
		n, _ := io.Copy(io.Discard, io.LimitReader(resp.Body, want))
		resp.Body.Close()
		cancel()
		if n > 0 {
			got = n
			break
		}
	}
	if got < 0 {
		v.Err = "测量请求失败"
		return v
	}
	secs := time.Since(start).Seconds()
	if secs <= 0 {
		secs = 0.001
	}
	v.MBps = float64(got) / 1048576 / secs
	return v
}

// baseOf: URL 的 scheme://host[:port] 部分 (无尾斜杠)。
func baseOf(u *url.URL) string {
	if u.Host == "" {
		return ""
	}
	scheme := "http"
	if u.Scheme != "" {
		scheme = u.Scheme
	}
	return scheme + "://" + u.Host
}

// SpeedTestAll: 并发测全部集群节点, 入口排最前, 其余按速度降序。
func (m *Manager) SpeedTestAll() ([]NodeSpeedView, error) {
	bases, err := m.clusterPanelBases()
	if err != nil {
		return nil, err
	}
	relPath, fileSize, err := m.pickSpeedTestFile()
	if err != nil {
		return nil, err
	}
	out := make([]NodeSpeedView, len(bases))
	var wg sync.WaitGroup
	for i, mem := range bases {
		wg.Add(1)
		go func(i int, mem speedTestMember) {
			defer wg.Done()
			out[i] = m.speedTestOne(mem, relPath, fileSize)
		}(i, mem)
	}
	wg.Wait()
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Self != out[j].Self {
			return out[i].Self
		}
		return out[i].MBps > out[j].MBps
	})
	return out, nil
}

