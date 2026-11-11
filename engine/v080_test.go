package engine

// v080_test.go — v0.8.0 端到端: 跟随 AFD 面板的 302 跨节点调度。
//
// 这是客户端最关键的路径, 之前完全没被测过:
//   面板 GET /api/files/download?name=X
//     → 302 Location: {节点}/api/files/download?name=X&xauth={exp}.{hmac}
//   客户端跟随重定向 → 跨 host 时 Go 会剥掉 Cookie 与 Authorization
//     → 节点只认 xauth 签名放行 (服务端就是这个设计)
//   Range 头必须**跨重定向保留**, 否则分段下载拿到的不是分段。
//
// 用两个 httptest 服务器模拟"面板 + 节点", 签名算法与真实服务端一致:
//   HMAC-SHA256(gossip_secret, "panel-dl|<相对路径>|<exp>")

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testGossipSecret = "test-gossip-secret"

// dispatchAuth: 生成 xauth (exp.hmac) —— 与 internal/api/webui_dispatch.go 同构。
func dispatchAuth(secret, rel string, exp int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "panel-dl|%s|%d", rel, exp)
	return fmt.Sprintf("%d.%s", exp, hex.EncodeToString(mac.Sum(nil)))
}

// verifyDispatchAuth: 校验 xauth。
func verifyDispatchAuth(secret, rel, got string) bool {
	dot := strings.LastIndex(got, ".")
	if dot <= 0 {
		return false
	}
	exp, err := strconv.ParseInt(got[:dot], 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return false
	}
	want := dispatchAuth(secret, rel, exp)
	return subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}

// dispatchNode: 模拟集群里的一个节点 —— 只认 xauth 签名 (跨 host 时 cookie
// 已被客户端剥掉, 真实节点也是这么放行的)。
type dispatchNode struct {
	secret  string
	payload []byte
	// 统计: 收到的请求里有多少带上了 Range
	withRange atomic64
	served    atomic64
}

type atomic64 struct{ v int64 }

func (a *atomic64) inc()       { a.v++ }
func (a *atomic64) get() int64 { return a.v }

func (n *dispatchNode) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("name")
		xauth := r.URL.Query().Get("xauth")
		if xauth == "" || !verifyDispatchAuth(n.secret, name, xauth) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid dispatch token","code":401}`))
			return
		}
		total := int64(len(n.payload))
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
			return
		}
		start, end := int64(0), total-1
		rng := r.Header.Get("Range")
		if rng != "" {
			n.withRange.inc()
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
			n.served.inc()
			_, _ = w.Write(n.payload[start : end+1])
			return
		}
		w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
		n.served.inc()
		_, _ = w.Write(n.payload)
	})
}

// TestV080_Follows302Dispatch: 客户端经面板 302 调度到节点, 仍能分段下完,
// 且 Range 头跨重定向保留 (否则拿到的不是分段而是整份)。
func TestV080_Follows302Dispatch(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 5<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	node := &dispatchNode{secret: testGossipSecret, payload: payload}
	nodeSrv := httptest.NewServer(node.handler())
	defer nodeSrv.Close()

	// 面板: 登录 / 文件列表 / 下载一律 302 到节点 (带 xauth)
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/web-auth/login":
			http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "sess-panel"})
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "token": "tok-panel"})
		case r.URL.Path == "/api/files":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "movie.mp4", "size": len(payload), "is_dir": false, "mod_time": "11-04 10:00"},
			})
		case r.URL.Path == "/api/files/download":
			name := r.URL.Query().Get("name")
			exp := time.Now().Add(30 * time.Minute).Unix()
			loc := nodeSrv.URL + "/api/files/download?name=" + url.QueryEscape(name) +
				"&xauth=" + dispatchAuth(testGossipSecret, name, exp)
			http.Redirect(w, r, loc, http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer panel.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Login(panel.URL, "u", "p"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	lib, err := m.FileLibrary("")
	if err != nil {
		t.Fatalf("FileLibrary: %v", err)
	}
	if len(lib.Entries) != 1 || lib.Entries[0].Name != "movie.mp4" {
		t.Fatalf("文件库不对: %+v", lib.Entries)
	}
	outDir := tmpDir(t)
	id, err := m.BuildMultiSourceTask("movie.mp4", outDir, 4)
	if err != nil {
		t.Fatalf("BuildMultiSourceTask: %v", err)
	}
	st := waitTask(t, m, id, 60*time.Second)
	if st.Status != "done" {
		t.Fatalf("状态 = %q err=%q, 期望 done", st.Status, st.Error)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "movie.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(got) != sha256.Sum256(payload) {
		t.Fatal("经 302 调度下载的内容与源不一致")
	}
	if node.withRange.get() == 0 {
		t.Fatal("节点没收到任何 Range 请求 —— Range 头没有跨重定向保留")
	}
}

// TestV080_DispatchWithoutValidToken_Fails: 节点拒绝非法签名时, 客户端应
// 报出可读的错误 (而不是静默卡住或写坏文件)。
func TestV080_DispatchWithoutValidToken_Fails(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 1<<20)
	node := &dispatchNode{secret: "another-secret", payload: payload} // 签名密钥不同
	nodeSrv := httptest.NewServer(node.handler())
	defer nodeSrv.Close()

	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/web-auth/login":
			http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "sess-panel"})
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "token": "tok"})
		case r.URL.Path == "/api/files/download":
			name := r.URL.Query().Get("name")
			exp := time.Now().Add(30 * time.Minute).Unix()
			loc := nodeSrv.URL + "/api/files/download?name=" + url.QueryEscape(name) +
				"&xauth=" + dispatchAuth(testGossipSecret, name, exp)
			http.Redirect(w, r, loc, http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer panel.Close()

	m, _ := NewManager()
	if _, err := m.Login(panel.URL, "u", "p"); err != nil {
		t.Fatal(err)
	}
	outDir := tmpDir(t)
	// 直接起一个任务 (绕过文件库)
	id, err := m.StartURL(panel.URL+"/api/files/download?name=movie.mp4", outDir, 2)
	if err == nil {
		st := waitTask(t, m, id, 30*time.Second)
		if st.Status == "done" {
			t.Fatal("签名无效却下载成功了 —— 不应该")
		}
		if st.Error == "" {
			t.Fatal("失败时应有错误信息")
		}
	}
}

// TestV080_RedirectNodeAttribution: 面板轮询调度 (部分请求自己吐、部分
// 302 给集群节点) 时, per_node 必须按**实际供数节点**拆分。
//
// v0.8.4 修复前: 分段记账取 ss.src.Label (入口源), 302 目标出的字节全部
// 记到面板源头上 —— 真实集群里 HK 出了一半字节, UI 却只显示 SZ 一个节点。
func TestV080_RedirectNodeAttribution(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	// 40MB → 5 段: 冷启动侦察门会把首段串行化 (先自答建立入口基线),
	// 旁路探测需要一两个拒跟周期才能把节点速度测出来放行 —— 任务太短
	// 会在探测完成前跑完, 节点拿不到段 (竞态 flaky)。
	payload := make([]byte, 40<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	node := &dispatchNode{secret: testGossipSecret, payload: payload}
	nodeSrv := httptest.NewServer(node.handler())
	defer nodeSrv.Close()

	local := &multiRangeServer{payload: payload} // 面板自己吐 Range
	var dlHits atomic.Int64                      // 面板收到的下载请求数 (含被 302 的)

	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/web-auth/login":
			http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "sess-panel"})
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "token": "tok-panel"})
		case "/api/files":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "movie.mp4", "size": len(payload), "is_dir": false, "mod_time": "11-04 10:00"},
			})
		case "/api/cluster/nodes":
			// 与真实服务端一致: 成员带 tags.tracker_url (memberPanelBase 的来源)
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "SZ", "addr": "8.8.8.8", "tags": map[string]any{"tracker_url": "https://afd.ll264a.xin/announce"}},
				{"name": "HK200", "addr": "9.9.9.9", "tags": map[string]any{"tracker_url": nodeSrv.URL + "/announce"}},
			})
		case "/api/files/download":
			// 轮询: 第 2、4、6…个请求 302 → 节点, 其余自己吐 (v3.19.77 语义)
			if dlHits.Add(1)%2 == 0 {
				name := r.URL.Query().Get("name")
				exp := time.Now().Add(30 * time.Minute).Unix()
				loc := nodeSrv.URL + "/api/files/download?name=" + url.QueryEscape(name) +
					"&xauth=" + dispatchAuth(testGossipSecret, name, exp)
				http.Redirect(w, r, loc, http.StatusFound)
				return
			}
			local.ServeHTTP(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer panel.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Login(panel.URL, "u", "p"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	outDir := tmpDir(t)
	id, err := m.BuildMultiSourceTask("movie.mp4", outDir, 4)
	if err != nil {
		t.Fatalf("BuildMultiSourceTask: %v", err)
	}
	st := waitTask(t, m, id, 60*time.Second)
	if st.Status != "done" {
		t.Fatalf("状态 = %q err=%q, 期望 done", st.Status, st.Error)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "movie.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(got) != sha256.Sum256(payload) {
		t.Fatal("经轮询调度下载的内容与源不一致")
	}
	// 两个真实供数节点 (面板直吐 + 节点) 都必须出现在 per_node 里
	if node.served.get() == 0 {
		t.Fatal("节点没有供任何数据 —— 轮询没生效, 测试失真")
	}
	if local.hits.Load() == 0 {
		t.Fatal("面板没有直接吐过数据 —— 测试失真")
	}
	labels := map[string]int64{}
	for _, p := range st.PerNode {
		labels[p.Label] = p.Bytes
	}
	if len(labels) < 2 {
		t.Fatalf("应有 ≥2 个实际供数节点, got %+v (302 目标的字节被记到入口源上了)", labels)
	}
	// 节点显示名: nameMap 把调度目标 host 翻译成集群里的 "HK200"
	if labels["HK200"] <= 0 {
		t.Fatalf("应显示集群节点名 HK200 而非裸 host, got %+v", labels)
	}
	for l, b := range labels {
		if b <= 0 {
			t.Fatalf("节点 %s 贡献 0 字节", l)
		}
	}
}

// TestV080_Dispatch404DoesNotPenalizeSource: 被调度的节点恰好没这文件时
// 对 302 请求回 404 (v3.19.77 文档行为: 竞态/清理)。客户端应重连调度
// URL 让调度器另挑一台 —— 且**不罚入口源**: 否则几轮竞态就能把健康的
// 面板源打成"已停用", 多源任务失去轮转能力。
func TestV080_Dispatch404DoesNotPenalizeSource(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 20<<20) // 20MB → 3 段
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	// 节点: 第一个请求 404 (竞态), 之后正常供流
	var node404 atomic.Int64
	node := &dispatchNode{secret: testGossipSecret, payload: payload}
	nodeHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if node404.Add(1) == 1 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		node.handler().ServeHTTP(w, r)
	})
	nodeSrv := httptest.NewServer(nodeHandler)
	defer nodeSrv.Close()

	local := &multiRangeServer{payload: payload}
	var dlHits atomic.Int64

	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/web-auth/login":
			http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "sess-panel"})
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "token": "tok-panel"})
		case "/api/files":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "movie.mp4", "size": len(payload), "is_dir": false, "mod_time": "11-04 10:00"},
			})
		case "/api/files/download":
			if dlHits.Add(1)%2 == 0 {
				name := r.URL.Query().Get("name")
				exp := time.Now().Add(30 * time.Minute).Unix()
				loc := nodeSrv.URL + "/api/files/download?name=" + url.QueryEscape(name) +
					"&xauth=" + dispatchAuth(testGossipSecret, name, exp)
				http.Redirect(w, r, loc, http.StatusFound)
				return
			}
			local.ServeHTTP(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer panel.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Login(panel.URL, "u", "p"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	outDir := tmpDir(t)
	id, err := m.BuildMultiSourceTask("movie.mp4", outDir, 4)
	if err != nil {
		t.Fatalf("BuildMultiSourceTask: %v", err)
	}
	st := waitTask(t, m, id, 60*time.Second)
	if st.Status != "done" {
		t.Fatalf("状态 = %q err=%q, 期望 done (一次调度竞态不该让任务失败)", st.Status, st.Error)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "movie.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(got) != sha256.Sum256(payload) {
		t.Fatal("竞态重试后的内容与源不一致")
	}
	if len(st.Health) == 0 {
		t.Fatal("health 视图为空")
	}
	if st.Health[0].Down {
		t.Fatal("入口源被 404 竞态打成已停用 —— 不该惩罚入口源")
	}
	if st.Health[0].Fails != 0 {
		t.Fatalf("入口源 fails = %d, 调度竞态不应计入源失败", st.Health[0].Fails)
	}
}

// TestV080_PinEntryLocksToEntryServer: 设置「锁定入口节点」后, 面板 302
// 到集群节点时客户端拒跟 (只损失一次请求头), 重连直至入口直连供流 ——
// 跨境节点远慢于入口时 (实测 SZ 25MB/s vs HK 0.4MB/s), 锁定反而更快。
func TestV080_PinEntryLocksToEntryServer(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 12<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	node := &dispatchNode{secret: testGossipSecret, payload: payload}
	nodeSrv := httptest.NewServer(node.handler())
	defer nodeSrv.Close()

	// 面板按请求计数: 奇数次 302 → 节点, 偶数次自己吐 (模拟服务端全局
	// 轮询 —— 客户端拒跟一次后, 下一发命中入口)。若锁不生效, 节点会
	// 拿到一半字节; 锁生效则节点 served == 0。
	var dlHits atomic.Int64
	local := &multiRangeServer{payload: payload}
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/web-auth/login":
			http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "sess-panel"})
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "token": "tok-panel"})
		case "/api/files":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "movie.mp4", "size": len(payload), "is_dir": false, "mod_time": "11-04 10:00"},
			})
		case "/api/files/download":
			if dlHits.Add(1)%2 == 1 {
				name := r.URL.Query().Get("name")
				exp := time.Now().Add(30 * time.Minute).Unix()
				loc := nodeSrv.URL + "/api/files/download?name=" + url.QueryEscape(name) +
					"&xauth=" + dispatchAuth(testGossipSecret, name, exp)
				http.Redirect(w, r, loc, http.StatusFound)
				return
			}
			local.ServeHTTP(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer panel.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Login(panel.URL, "u", "p"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	if err := m.SetPinEntry(true); err != nil {
		t.Fatalf("SetPinEntry: %v", err)
	}
	if !m.PinEntry() {
		t.Fatal("PinEntry 应已开启")
	}
	outDir := tmpDir(t)
	id, err := m.BuildMultiSourceTask("movie.mp4", outDir, 4)
	if err != nil {
		t.Fatalf("BuildMultiSourceTask: %v", err)
	}
	st := waitTask(t, m, id, 60*time.Second)
	if st.Status != "done" {
		t.Fatalf("状态 = %q err=%q, 期望 done (锁定入口不应卡死或报错)", st.Status, st.Error)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "movie.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(got) != sha256.Sum256(payload) {
		t.Fatal("锁定入口下载的内容与源不一致")
	}
	// 锁定后节点不应拿到任何字节: 被拒的 302 没有 body 被读取
	if node.served.get() != 0 {
		t.Fatalf("锁定入口后节点仍供流 %d 次 —— 302 没有被拒掉", node.served.get())
	}
	// per_node 只剩入口源一个供数节点
	labels := map[string]int64{}
	for _, p := range st.PerNode {
		labels[p.Label] = p.Bytes
	}
	if len(labels) != 1 {
		t.Fatalf("锁定后应只有入口源一个供数节点, got %+v", labels)
	}
	// 关掉 → 设置落盘 (只影响新建任务)
	if err := m.SetPinEntry(false); err != nil {
		t.Fatalf("SetPinEntry(false): %v", err)
	}
	if m.PinEntry() {
		t.Fatal("PinEntry 应已关闭")
	}
}

// TestV080_SlowSourceDemoted: 吞吐感知选源 —— 快慢悬殊时 (慢源 4s/段 vs
// 快源即时), 慢源只拿首样本+探测份额, 大部分段走快源。旧"字节均分"会把
// 任务拖到慢源的速度 (实测 HK 0.4MB/s 把 SZ 25MB/s 拖成 0.21MB/s)。
func TestV080_SlowSourceDemoted(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	big := make([]byte, 8<<20) // 8MB → 8 段 (1MB/段)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	fast := &multiRangeServer{payload: big}
	fastSrv := httptest.NewServer(fast)
	defer fastSrv.Close()
	// 慢源: 每 1MB 拖 3s (≈0.33MB/s, 比快源差一个数量级还多)
	slowHits := atomic.Int64{}
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slowHits.Add(1)
		start, end := int64(0), int64(len(big)-1)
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
		}
		time.Sleep(3 * time.Second)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(big)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(big[start : end+1])
	})
	slowSrv := httptest.NewServer(slow)
	defer slowSrv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetChunkMB(1); err != nil {
		t.Fatal(err)
	}
	outDir := tmpDir(t)
	start := time.Now()
	id, err := m.StartMultiTask("f.bin", []Source{
		{URL: slowSrv.URL + "/f.bin", Label: "慢源", Kind: "url"},
		{URL: fastSrv.URL + "/f.bin", Label: "快源", Kind: "url"},
	}, outDir, 4)
	if err != nil {
		t.Fatalf("StartMultiTask: %v", err)
	}
	st := waitTask(t, m, id, 30*time.Second)
	elapsed := time.Since(start)
	if st.Status != "done" {
		t.Fatalf("状态 = %q err=%q, 期望 done", st.Status, st.Error)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "f.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(got) != sha256.Sum256(big) {
		t.Fatal("落盘内容与源不一致")
	}
	// 慢源只应拿到首样本 (1MB) + 8 段内偶发的探测份额 (<3 段)
	slowBytes := int64(0)
	fastBytes := int64(0)
	for _, h := range st.Health {
		switch h.Label {
		case "慢源":
			slowBytes = h.Bytes
		case "快源":
			fastBytes = h.Bytes
		}
	}
	if slowBytes > 3<<20 {
		t.Fatalf("慢源拿了 %d MB —— 均衡器没有把远慢的源降级", slowBytes>>20)
	}
	if fastBytes < 4<<20 {
		t.Fatalf("快源只出了 %d MB —— 大部分段没走快源", fastBytes>>20)
	}
	// 旧均分下 8 段至少 4 段落慢源 = ≥12s; 新逻辑应明显更快
	if elapsed > 15*time.Second {
		t.Fatalf("耗时 %v —— 慢源降级没生效", elapsed)
	}
}

// TestV080_AdaptiveAvoidanceProbesCheaply: v0.8.8 旁路探测 —— 主管道永远
// 不下载慢节点的整段 (v0.8.7 的探测是放行真分段, 慢节点上一个段挂 13 秒
// 还占死 worker); 被拒的 302 用 128KB 小请求异步测速, 慢节点恢复可发现。
// 同时断言无拆段级联 (慢节点超时不再触发全局 shrinkPending)。
func TestV080_AdaptiveAvoidanceProbesCheaply(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 16<<20) // 16MB → 4 段 (4MB/段)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	// 慢节点: 每个请求拖 2.5s (≈0.05MB/s @128KB 探测, 数量级差距拉满)
	var slowFull, slowProbes atomic.Int64
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := r.Header.Get("Range")
		time.Sleep(2 * time.Second)
		start, end := int64(0), int64(len(payload)-1)
		if strings.HasPrefix(rng, "bytes=") {
			parts := strings.SplitN(strings.TrimPrefix(rng, "bytes="), "-", 2)
			if v, err := strconv.ParseInt(parts[0], 10, 64); err == nil {
				start = v
			}
			if len(parts) == 2 && parts[1] != "" {
				if v, err := strconv.ParseInt(parts[1], 10, 64); err == nil {
					end = v
				}
			}
			if end-start+1 > 1<<20 {
				slowFull.Add(1) // >1MB = 主管道的真分段溜进来了
			} else {
				slowProbes.Add(1) // ≤128KB = 旁路探测
			}
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer slowSrv.Close()

	local := &multiRangeServer{payload: payload}
	var dlHits atomic.Int64
	// 面板: 第偶数次请求 302 → 慢节点, 第奇数次自己吐 —— 首请求自答,
	// 先建立入口吞吐基线, 后续 302 全部满足避让条件。
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/web-auth/login":
			http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "sess-panel"})
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "token": "tok-panel"})
		case "/api/files":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "movie.mp4", "size": len(payload), "is_dir": false, "mod_time": "11-04 10:00"},
			})
		case "/api/files/download":
			if dlHits.Add(1)%2 == 0 {
				name := r.URL.Query().Get("name")
				exp := time.Now().Add(30 * time.Minute).Unix()
				loc := slowSrv.URL + "/api/files/download?name=" + url.QueryEscape(name) +
					"&xauth=" + dispatchAuth(testGossipSecret, name, exp)
				http.Redirect(w, r, loc, http.StatusFound)
				return
			}
			local.ServeHTTP(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer panel.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Login(panel.URL, "u", "p"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	if err := m.SetChunkMB(4); err != nil {
		t.Fatal(err)
	}
	outDir := tmpDir(t)
	id, err := m.BuildMultiSourceTask("movie.mp4", outDir, 4)
	if err != nil {
		t.Fatalf("BuildMultiSourceTask: %v", err)
	}
	start := time.Now()
	st := waitTask(t, m, id, 30*time.Second)
	elapsed := time.Since(start)
	if st.Status != "done" {
		t.Fatalf("状态 = %q err=%q, 期望 done", st.Status, st.Error)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "movie.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(got) != sha256.Sum256(payload) {
		t.Fatal("内容与源不一致")
	}
	// 冷启动容忍: 首个跨 host 重定向可能与入口测速竞态 (origin EWMA 还没
	// 建立, 避让规则只能放行), 至多 1 个引导段; 之后再无任何整段。
	if slowFull.Load() > 1 {
		t.Fatalf("慢节点供了 %d 个真分段 —— 主管道不该碰慢节点 (引导段至多 1 个)", slowFull.Load())
	}
	if slowProbes.Load() == 0 {
		t.Fatal("慢节点没收到任何旁路探测 —— 恢复发现机制失效")
	}
	if len(taskChunks(m, id)) != 4 {
		t.Fatalf("分段数 %d ≠ 初始 4 —— 发生了拆段级联 (慢节点超时误触发全局拆段)", len(taskChunks(m, id)))
	}
	if elapsed > 20*time.Second {
		t.Fatalf("耗时 %v —— 探测段还在阻塞主管道", elapsed)
	}
}

// TestV080_SpeedTestAll: 节点测速 —— 掷骰子命中各节点签名直链, 并发实测
// 吞吐。慢节点 (每请求拖 600ms) 的测得速度必须显著低于快节点 (即时)。
func TestV080_SpeedTestAll(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 16<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	// 慢节点: 每个请求拖 600ms (16MB 也要等 600ms 才开始吐)
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(600 * time.Millisecond)
		start, end := int64(0), int64(len(payload)-1)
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
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer slowSrv.Close()

	var dlHits atomic.Int64
	local := &multiRangeServer{payload: payload}
	// SZ 成员的 tracker_url 需要指向面板自身 (Self 判定依据) —— 面板地址
	// 在 NewServer 之后才可知, 用变量回填 (handler 首次被调时必然已写入)。
	var panelBase atomic.Value
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/web-auth/login":
			http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "sess-panel"})
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "token": "tok-panel"})
		case "/api/files":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "movie.mp4", "size": len(payload), "is_dir": false, "mod_time": "11-05 10:00"},
			})
		case "/api/cluster/nodes":
			base, _ := panelBase.Load().(string)
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "SZ", "addr": "8.8.8.8", "tags": map[string]any{"tracker_url": base + "/announce"}},
				{"name": "HK200", "addr": "9.9.9.9", "tags": map[string]any{"tracker_url": slowSrv.URL + "/announce"}},
			})
		case "/api/files/download":
			if dlHits.Add(1)%2 == 1 {
				// 奇数次: 入口自答 (SZ 测速走这里)
				local.ServeHTTP(w, r)
				return
			}
			// 偶数次: 302 → 慢节点 (HK 测速抓这个签名直链)
			name := r.URL.Query().Get("name")
			exp := time.Now().Add(30 * time.Minute).Unix()
			loc := slowSrv.URL + "/api/files/download?name=" + url.QueryEscape(name) +
				"&xauth=" + dispatchAuth(testGossipSecret, name, exp)
			http.Redirect(w, r, loc, http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer panel.Close()
	panelBase.Store(panel.URL)

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Login(panel.URL, "u", "p"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	rows, err := m.SpeedTestAll()
	if err != nil {
		t.Fatalf("SpeedTestAll: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("应测 2 个节点, got %d", len(rows))
	}
	byName := map[string]NodeSpeedView{}
	for _, r := range rows {
		byName[r.Name] = r
	}
	sz, ok := byName["SZ"]
	if !ok || sz.Err != "" || sz.MBps <= 0 {
		t.Fatalf("SZ 测速失败: %+v", sz)
	}
	if !sz.Self {
		t.Fatal("SZ 应标记为入口 (Self)")
	}
	hk, ok := byName["HK200"]
	if !ok || hk.Err != "" || hk.MBps <= 0 {
		t.Fatalf("HK200 测速失败: %+v", hk)
	}
	if hk.MBps >= sz.MBps/2 {
		t.Fatalf("慢节点 (%.1f MB/s) 不应测出接近快节点 (%.1f MB/s) 的速度", hk.MBps, sz.MBps)
	}
	if rows[0].Name != "SZ" {
		t.Fatalf("入口应排最前, got %s", rows[0].Name)
	}
}

// TestV080_PauseIsNotAnError: 暂停任务不应被记成"失败" —— 界面会显示红色
// 报错 "重试 6 次仍失败: 已暂停", 但这是用户自己点的暂停。
func TestV080_PauseIsNotAnError(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 24<<20)
	srv := httptest.NewServer(&slowRangeServer{payload: payload, delay: 150 * time.Millisecond})
	defer srv.Close()
	outDir := tmpDir(t)
	m, _ := NewManager()
	if err := m.SetChunkMB(2); err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(srv.URL+"/p.bin", outDir, 2)
	if err != nil {
		t.Fatal(err)
	}
	// 等到有进度再暂停
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, tv := range m.States() {
			if tv.ID == id && tv.Done > 0 {
				goto paused
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
paused:
	m.Pause(id)
	time.Sleep(500 * time.Millisecond) // 等 worker 退出
	var st TaskView
	for _, tv := range m.States() {
		if tv.ID == id {
			st = tv
		}
	}
	if st.Status != "paused" {
		t.Fatalf("暂停后状态 = %q err=%q, 期望 paused", st.Status, st.Error)
	}
	if st.Error != "" {
		t.Fatalf("暂停不该产生错误信息, got %q", st.Error)
	}
}
