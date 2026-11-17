package engine

// cluster.go — 集群页数据源 (v0.14.0)。
//
// 数据端点 (均已存在于服务端):
//   GET /api/cluster/nodes  → 裸数组: 每节点 名称/地址/在线状态/负载/磁盘/
//                             区域/模式/延迟 (gossip 10s 心跳, 90s 判离线)
//   GET /api/cluster/status → 集群统计: 在线数/磁盘总量/版本/降级原因
//                             (集群未启用时匿名可用, Enabled=false)
//   GET /api/web-auth/check → 登录态 + 用户 (username/nickname/avatarV)
//   GET /api/version        → 服务端版本
//   GET /api/web-auth/avatar → 头像图片直出 (公开读, avatarV 作缓存戳)
//
// 坑位备忘: /api/cluster/nodes 是裸数组不是信封; disk/ping 可为 null;
// ping null = 无数据 (本机节点恒 null); 服务端无 per-node 版本字段。

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// NodeView: 集群节点 (v0.14.0 扩展: 磁盘/延迟/负载/区域)。
type NodeView struct {
	Name    string `json:"name"`
	Addr    string `json:"addr"`
	Status  string `json:"status"` // online | offline
	ID      string `json:"id"`
	IsLocal bool   `json:"is_local"`

	Load    int    `json:"load"`                // 节点任务负载
	Region  string `json:"region,omitempty"`    // 区域 (gossip tags)
	Mode    string `json:"mode,omitempty"`      // both | upload_only | download_only
	DataDir string `json:"data_dir,omitempty"`

	DiskTotal int64   `json:"disk_total,omitempty"`
	DiskAvail int64   `json:"disk_avail,omitempty"`
	DiskUsed  int64   `json:"disk_used,omitempty"`
	DiskPct   float64 `json:"disk_pct,omitempty"`

	PingMs  int64 `json:"ping_ms,omitempty"`  // 0 = 无数据
	PingAvg int64 `json:"ping_avg,omitempty"` // 0 = 无数据
}

// rawClusterNode: /api/cluster/nodes 的原始条目 (disk/ping 可为 null → 指针)。
type rawClusterNode struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Addr    string `json:"addr"`
	Status  string `json:"status"`
	Load    int    `json:"load"`
	IsLocal bool   `json:"is_local"`
	Disk    *struct {
		Total     int64   `json:"total"`
		Available int64   `json:"available"`
		Used      int64   `json:"used"`
		Percent   float64 `json:"percent"`
	} `json:"disk"`
	DataDir  string `json:"data_dir"`
	Region   string `json:"region"`
	Mode     string `json:"mode"`
	PingMs   *int64 `json:"ping_ms"`
	PingAvg  *int64 `json:"ping_avg"`
	DeviceID string `json:"device_id"`
}

// ClusterStatusView: 集群统计 (在线数/磁盘/版本/降级)。
type ClusterStatusView struct {
	Enabled        bool   `json:"enabled"`
	TotalNodes     int    `json:"total_nodes"`
	OnlineNodes    int    `json:"online_nodes"`
	OfflineNodes   int    `json:"offline_nodes"`
	Version        string `json:"version,omitempty"`
	DiskTotal      int64  `json:"disk_total,omitempty"`
	DiskFree       int64  `json:"disk_free,omitempty"`
	DiskUsed       int64  `json:"disk_used,omitempty"`
	Degraded       bool   `json:"degraded"`
	DegradedReason string `json:"degraded_reason,omitempty"`
}

// ServerCardView: 服务器卡片 (头像/用户/版本)。
type ServerCardView struct {
	Base      string `json:"base"`
	Username  string `json:"username"`
	Nickname  string `json:"nickname,omitempty"`
	AvatarURL string `json:"avatar_url,omitempty"` // 直出图片 URL (前端 <img> 直挂)
	Version   string `json:"version,omitempty"`
	OK        bool   `json:"ok"` // check 探测是否成功 (失败 = 会话可能过期)
}

// ClusterNodes: 登录服务器的 /api/cluster/nodes → 节点富状态列表。
// 未登录报错; 401 走 markUnauthorized 弹回登录。
func (m *Manager) ClusterNodes() ([]NodeView, error) {
	if m.Session().Mode != "cluster" {
		return nil, fmt.Errorf("未登录服务器")
	}
	srv := m.currentServer()
	var raw []rawClusterNode
	if err := m.cl.panelGetWith(srv, "/api/cluster/nodes", &raw); err != nil {
		var he *HTTPError
		if errors.As(err, &he) && he.Code == 401 {
			m.markUnauthorized()
		}
		return nil, err
	}
	out := make([]NodeView, 0, len(raw))
	for _, r := range raw {
		n := NodeView{
			Name: r.Name, Addr: r.Addr, Status: r.Status, ID: r.ID,
			IsLocal: r.IsLocal, Load: r.Load,
			Region: r.Region, Mode: r.Mode, DataDir: r.DataDir,
		}
		if r.Disk != nil {
			n.DiskTotal, n.DiskAvail, n.DiskUsed, n.DiskPct =
				r.Disk.Total, r.Disk.Available, r.Disk.Used, r.Disk.Percent
		}
		if r.PingMs != nil {
			n.PingMs = *r.PingMs
		}
		if r.PingAvg != nil {
			n.PingAvg = *r.PingAvg
		}
		out = append(out, n)
	}
	// 在线优先, 同态按名称排
	sortNodes(out)
	return out, nil
}

func sortNodes(nodes []NodeView) {
	for i := 0; i < len(nodes); i++ {
		for j := i + 1; j < len(nodes); j++ {
			oi, oj := nodes[i].Status == "online", nodes[j].Status == "online"
			if oi != oj {
				if !oi {
					nodes[i], nodes[j] = nodes[j], nodes[i]
				}
				continue
			}
			if nodes[i].Name > nodes[j].Name {
				nodes[i], nodes[j] = nodes[j], nodes[i]
			}
		}
	}
}

// ClusterStatus: 集群统计 (集群未启用时 Enabled=false, 其余字段为零值)。
func (m *Manager) ClusterStatus() (ClusterStatusView, error) {
	if m.Session().Mode != "cluster" {
		return ClusterStatusView{}, fmt.Errorf("未登录服务器")
	}
	srv := m.currentServer()
	var raw struct {
		ClusterEnabled bool   `json:"cluster_enabled"`
		TotalNodes     int    `json:"total_nodes"`
		OnlineNodes    int    `json:"online_nodes"`
		OfflineNodes   int    `json:"offline_nodes"`
		Version        string `json:"version"`
		DiskTotal      int64  `json:"disk_total"`
		DiskFree       int64  `json:"disk_free"`
		DiskUsed       int64  `json:"disk_used"`
		ClusterDegraded bool  `json:"cluster_degraded"`
		DegradedReason string `json:"degraded_reason"`
	}
	if err := m.cl.panelGetWith(srv, "/api/cluster/status", &raw); err != nil {
		var he *HTTPError
		if errors.As(err, &he) && he.Code == 401 {
			m.markUnauthorized()
		}
		return ClusterStatusView{}, err
	}
	return ClusterStatusView{
		Enabled:        raw.ClusterEnabled,
		TotalNodes:     raw.TotalNodes,
		OnlineNodes:    raw.OnlineNodes,
		OfflineNodes:   raw.OfflineNodes,
		Version:        raw.Version,
		DiskTotal:      raw.DiskTotal,
		DiskFree:       raw.DiskFree,
		DiskUsed:       raw.DiskUsed,
		Degraded:       raw.ClusterDegraded,
		DegradedReason: raw.DegradedReason,
	}, nil
}

// ServerCardView / rawWebAuthCheck: 服务器卡片数据。
type rawWebAuthCheck struct {
	User struct {
		Username  string `json:"username"`
		Nickname  string `json:"nickname"`
		IsDefault bool   `json:"is_default"`
		AvatarV   int64  `json:"avatarV"`
	} `json:"user"`
}

// serverCardsTTL: 服务器卡片缓存有效期 (v0.36.1 —— 文件库/设置页铺开身份
// 展示后, 卡片数据被多界面共用; 每次调用全量重探 = 每台 2 个请求的流量
// 不可接受)。昵称/头像/版本变化频率低, 30s 足够。
const serverCardsTTL = 30 * time.Second

// ServerCards: 逐台已登录服务器拉 用户/版本 → 卡片列表 (30s 缓存)。
// 单台失败不影响其它 (OK=false, 用户名回退配置里的账号)。
// v0.33.0 并发化 (SpeedTestAll 同款): 旧版逐台串行, 一台黑洞 (服务端挂住
// 等 panelTimeout 60s × 2 个请求) 拖住整个卡片列表。
func (m *Manager) ServerCards() []ServerCardView {
	if c := m.serverCardsCache.Load(); c != nil &&
		time.Since(time.Unix(0, m.serverCardsAt.Load())) < serverCardsTTL {
		return *c
	}
	return m.serverCardsProbe(false)
}

// ServerCardsRefresh: 绕过缓存强制探测 (集群页手动刷新 / 前端登录后主动取新)。
func (m *Manager) ServerCardsRefresh() []ServerCardView {
	return m.serverCardsProbe(true)
}

// serverCardsProbe: single-flight 探测并回填缓存; force=false 时拿锁后
// 复查缓存 (并发调用可能已在等锁期间完成探测)。
func (m *Manager) serverCardsProbe(force bool) []ServerCardView {
	m.serverCardsMu.Lock()
	defer m.serverCardsMu.Unlock()
	if !force {
		if c := m.serverCardsCache.Load(); c != nil &&
			time.Since(time.Unix(0, m.serverCardsAt.Load())) < serverCardsTTL {
			return *c
		}
	}
	out := m.serverCardsFetch()
	m.serverCardsCache.Store(&out)
	m.serverCardsAt.Store(time.Now().UnixNano())
	return out
}

// serverCardsFetch: 实际探测 (serverCardsMu 持有中)。
func (m *Manager) serverCardsFetch() []ServerCardView {
	servers := m.loggedServers()
	out := make([]ServerCardView, len(servers))
	var wg sync.WaitGroup
	for i, srv := range servers {
		wg.Add(1)
		go func(i int, srv Server) {
			defer wg.Done()
			card := ServerCardView{Base: srv.URL, OK: true}
			var chk rawWebAuthCheck
			if err := m.cl.panelGetWith(srv, "/api/web-auth/check", &chk); err != nil {
				card.OK = false
				card.Username = srv.User
			} else {
				card.Username = chk.User.Username
				card.Nickname = chk.User.Nickname
				if chk.User.AvatarV > 0 {
					card.AvatarURL = strings.TrimRight(srv.URL, "/") +
						"/api/web-auth/avatar?v=" + fmt.Sprintf("%d", chk.User.AvatarV)
				}
			}
			var ver struct {
				Version string `json:"version"`
			}
			if err := m.cl.panelGetWith(srv, "/api/version", &ver); err == nil {
				card.Version = ver.Version
			}
			if card.Username == "" {
				card.Username = srv.User
			}
			out[i] = card
		}(i, srv)
	}
	wg.Wait()
	return out
}
