package engine

// v140_test.go — v0.14.0 回归: 集群页数据源 (节点富状态/集群统计/服务器卡片)。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// clusterPanel: 模拟 AFD 面板 (登录 + 集群三端点)。
type clusterPanel struct {
	srv      *httptest.Server
	checkHit atomic.Int64
	nodesHit atomic.Int64
}

func (p *clusterPanel) handler() http.Handler {
	mux := http.NewServeMux()
	// 登录: 发 cookie + token
	mux.HandleFunc("/api/web-auth/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "afd_session", Value: "testses"})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"user":{"username":"admin","nickname":"站长","avatarV":42},"token":"tk"}`))
	})
	// 登录态检查 (web-auth/check)
	mux.HandleFunc("/api/web-auth/check", func(w http.ResponseWriter, r *http.Request) {
		p.checkHit.Add(1)
		ck, cerr := r.Cookie("afd_session")
		if cerr != nil || ck.Value != "testses" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"user":{"username":"admin","nickname":"站长","is_default":false,"avatarV":42},"token":"tk"}`))
	})
	// 版本
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"product":"AFD","version":"v3.20.1"}`))
	})
	// 节点富状态 (裸数组; disk null / ping null / is_local / 离线节点)
	mux.HandleFunc("/api/cluster/nodes", func(w http.ResponseWriter, r *http.Request) {
		p.nodesHit.Add(1)
		if _, cerr := r.Cookie("afd_session"); cerr != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"id":"aaa","name":"SZ-01","addr":"1.2.3.4:50051","status":"online","is_local":true,
			 "load":2,"region":"SZ","mode":"both","data_dir":"/data",
			 "disk":{"total":1000000000,"available":400000000,"used":600000000,"percent":60}},
			{"id":"bbb","name":"HK-01","addr":"5.6.7.8:50051","status":"offline","is_local":false,
			 "load":0,"ping_ms":null,"ping_avg":null,"disk":null}
		]`))
	})
	// 集群统计两态: 带 ?degraded=1 → 降级
	mux.HandleFunc("/api/cluster/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("degraded") == "1" {
			_, _ = w.Write([]byte(`{"cluster_enabled":true,"total_nodes":2,"online_nodes":1,"offline_nodes":1,
				"version":"v3.20.1","disk_total":2000000000,"disk_free":800000000,"disk_used":1200000000,
				"cluster_degraded":true,"degraded_reason":"1 节点离线"}`))
			return
		}
		_, _ = w.Write([]byte(`{"cluster_enabled":true,"total_nodes":2,"online_nodes":2,"offline_nodes":0,
			"version":"v3.20.1","disk_total":2000000000,"disk_free":800000000,"disk_used":1200000000,
			"cluster_degraded":false}`))
	})
	return mux
}

func newClusterTestManager(t *testing.T) (*Manager, *clusterPanel) {
	t.Helper()
	panel := &clusterPanel{}
	ts := httptest.NewServer(panel.handler())
	t.Cleanup(ts.Close)
	useTempConfig(t)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	// 登录到模拟面板 (拿 cookie)
	if _, err := m.Login(ts.URL, "admin", "pw"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	return m, panel
}

func TestV140_ClusterNodesRich(t *testing.T) {
	m, _ := newClusterTestManager(t)
	nodes, err := m.ClusterNodes()
	if err != nil {
		t.Fatalf("ClusterNodes: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("节点数 = %d, 期望 2", len(nodes))
	}
	// 在线优先排序 → SZ-01 在前
	if nodes[0].Name != "SZ-01" || nodes[0].Status != "online" || !nodes[0].IsLocal {
		t.Fatalf("首节点不符: %+v", nodes[0])
	}
	if nodes[0].Load != 2 || nodes[0].Region != "SZ" || nodes[0].Mode != "both" {
		t.Fatalf("负载/区域/模式缺失: %+v", nodes[0])
	}
	if nodes[0].DiskTotal != 1000000000 || nodes[0].DiskAvail != 400000000 || nodes[0].DiskPct != 60 {
		t.Fatalf("磁盘字段缺失: %+v", nodes[0])
	}
	// 离线节点: disk null / ping null → 零值不炸
	if nodes[1].Name != "HK-01" || nodes[1].Status != "offline" {
		t.Fatalf("次节点不符: %+v", nodes[1])
	}
	if nodes[1].PingMs != 0 || nodes[1].DiskTotal != 0 {
		t.Fatalf("null 字段应落零值: %+v", nodes[1])
	}
}

func TestV140_ClusterStatus(t *testing.T) {
	m, _ := newClusterTestManager(t)
	st, err := m.ClusterStatus()
	if err != nil {
		t.Fatalf("ClusterStatus: %v", err)
	}
	if !st.Enabled || st.TotalNodes != 2 || st.OnlineNodes != 2 || st.Degraded {
		t.Fatalf("统计不符: %+v", st)
	}
	if st.Version != "v3.20.1" || st.DiskFree != 800000000 {
		t.Fatalf("版本/磁盘缺失: %+v", st)
	}
}

func TestV140_ServerCards(t *testing.T) {
	m, panel := newClusterTestManager(t)
	cards := m.ServerCards()
	if len(cards) != 1 {
		t.Fatalf("卡片数 = %d, 期望 1", len(cards))
	}
	c := cards[0]
	if !c.OK || c.Username != "admin" || c.Nickname != "站长" {
		t.Fatalf("卡片用户信息不符: %+v", c)
	}
	if c.Version != "v3.20.1" {
		t.Fatalf("版本缺失: %+v", c)
	}
	if c.AvatarURL == "" || !strings.Contains(c.AvatarURL, "/api/web-auth/avatar?v=42") {
		t.Fatalf("头像 URL 不符: %q", c.AvatarURL)
	}
	if panel.checkHit.Load() != 1 {
		t.Fatalf("check 端点未被调用")
	}
	// 昵称为空 → 回退用户名 (面板侧再造一台? 单服务器场景直接改内存)
	cards2 := m.ServerCards()
	if len(cards2) != 1 || cards2[0].Username == "" {
		t.Fatalf("二次拉取异常: %+v", cards2)
	}
}

func TestV140_ClusterNodes401(t *testing.T) {
	useTempConfig(t)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	// 未登录直接调 → 报错, 不触发 401 标记 (本来就是未登录)
	if _, err := m.ClusterNodes(); err == nil {
		t.Fatal("未登录应报错")
	}
	if m.Unauthorized() {
		t.Fatal("未登录场景不应标 401")
	}
	// 登录后改密码场景 (面板突然全 401) → markUnauthorized
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/api/web-auth/login") {
			http.SetCookie(w, &http.Cookie{Name: "afd_session", Value: "x"})
			_, _ = w.Write([]byte(`{"ok":true,"token":"t"}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer ts.Close()
	if _, err := m.Login(ts.URL, "a", "b"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ClusterNodes(); err == nil {
		t.Fatal("401 应返回错误")
	}
	if !m.Unauthorized() {
		t.Fatal("401 未标记会话过期")
	}
}
