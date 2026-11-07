package engine

// v190_test.go — v0.19.0 回归: 任务级节点禁用。
//
//  1. 302 拒跟: 面板轮询把连接交替指到 nodeA/nodeB → 禁用 B → 全部字节
//     只从 A 出, B 零字节, 内容逐字节正确。
//  2. 入口源跳过: 被禁 host 是任务入口源本身 → 选源跳过。
//  3. 持久化: 禁用集合进 manifest, 重启 (NewManager) 恢复。

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// (节点/xauth 夹具复用 v080_test.go 的 dispatchNode + dispatchAuth)

// TestV190_BlockNodeRejections: 面板轮询 302 到 A/B 两节点; 任务禁用 B 后
// B 零供流, 全部从 A 出。
func TestV190_BlockNodeRejections(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 6<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	nodeA := &dispatchNode{secret: testGossipSecret, payload: payload}
	nodeB := &dispatchNode{secret: testGossipSecret, payload: payload}
	nodeASrv := httptest.NewServer(nodeA.handler())
	defer nodeASrv.Close()
	nodeBSrv := httptest.NewServer(nodeB.handler())
	defer nodeBSrv.Close()

	var round atomic.Int64
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/web-auth/login":
			http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "s"})
			_, _ = w.Write([]byte(`{"ok":true,"token":"t"}`))
		case "/api/files":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "movie.mp4", "size": len(payload), "is_dir": false},
			})
		case "/api/files/download":
			name := r.URL.Query().Get("name")
			exp := time.Now().Add(30 * time.Minute).Unix()
			// 偶数轮 → A, 奇数轮 → B (轮询调度的 fake)
			var dst *httptest.Server
			if round.Add(1)%2 == 0 {
				dst = nodeASrv
			} else {
				dst = nodeBSrv
			}
			loc := dst.URL + "/api/files/download?name=" + url.QueryEscape(name) +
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
		t.Fatal(err)
	}
	id, err := m.BuildMultiSourceTask("movie.mp4", t.TempDir(), 4)
	if err != nil {
		t.Fatal(err)
	}
	// 立即禁用节点 B (还没出力前就禁 —— 正是真实使用方式)
	bHost := sourceHostOf(nodeBSrv.URL)
	if err := m.SetTaskNodeBlocked(id, bHost, true); err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, m, id, "done")
	if st.Status != "done" {
		t.Fatalf("应完成, got %s err=%s", st.Status, st.Error)
	}
	// 内容逐字节正确 (拒跟重连不能写坏文件)
	data, err := os.ReadFile(st.Path)
	if err != nil || len(data) != len(payload) {
		t.Fatalf("内容读取/长度不符: %v len=%d", err, len(data))
	}
	sumA := sha256.Sum256(data)
	sumB := sha256.Sum256(payload)
	if hex.EncodeToString(sumA[:]) != hex.EncodeToString(sumB[:]) {
		t.Fatal("SHA-256 不符 —— 禁用拒跟写坏了文件")
	}
	// B 零供流 (302 可能指过去但拒跟不拉 body); A 供全部
	if b := bytesFromStats(m, id, bHost); b != 0 {
		t.Fatalf("被禁节点 B 不应供流: bytes=%d", b)
	}
	if a := bytesFromStats(m, id, sourceHostOf(nodeASrv.URL)); a != int64(len(payload)) {
		t.Fatalf("A 应供全部字节: got %d want %d", a, len(payload))
	}
}

// bytesFromStats: 从 TaskView.PerNode 里取指定 label 的供流字节。
func bytesFromStats(m *Manager, id, label string) int64 {
	for _, st := range m.States() {
		if st.ID != id {
			continue
		}
		for _, pn := range st.PerNode {
			if pn.Label == label {
				return pn.Bytes
			}
		}
	}
	return 0
}

// TestV190_BlockPersistence: 禁用集合进 manifest, 重启 (NewManager) 恢复。
func TestV190_BlockPersistence(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 1<<20)
	rand.Read(payload)
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()

	m1, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m1.StartURL(srv.URL+"/f.bin", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	host := sourceHostOf(srv.URL)
	if err := m1.SetTaskNodeBlocked(id, host, true); err != nil {
		t.Fatal(err)
	}

	// 模拟重启 (同一配置目录)
	m2, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	tt := m2.task(id)
	if tt == nil {
		t.Fatal("重启后任务应恢复")
	}
	if !tt.isBlocked(host) {
		t.Fatal("重启后禁用集合应恢复")
	}
}

// TestV190_EntrySourceSkipped: 被禁 host 是入口源 → pickSource 跳过,
// 单源任务直接"所有源均不可用"而不是硬吃禁用节点。
func TestV190_EntrySourceSkipped(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 4<<20)
	rand.Read(payload)
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetChunkMB(1); err != nil { // 1MB × 4 段: 暂停时必未完成
		t.Fatal(err)
	}
	id, err := m.StartURL(srv.URL+"/f.bin", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	m.Pause(id) // 立即暂停 (段在途, 剩余段未开始 → 不会瞬间 done)
	waitStatus(t, m, id, "paused")
	host := sourceHostOf(srv.URL)
	if err := m.SetTaskNodeBlocked(id, host, true); err != nil {
		t.Fatal(err)
	}
	m.Resume(id)
	// 单源被禁 → 分段抓不到源 → 任务级失败 (错误可见), 而不是照常供流
	st := waitStatus(t, m, id, "error")
	if st.RetryIn <= 0 {
		t.Fatal("禁用导致的失败也应进自动重试退避 (用户解禁后可自愈)")
	}
	// 解禁 → 重试启动后应能继续下载
	if err := m.SetTaskNodeBlocked(id, host, false); err != nil {
		t.Fatal(err)
	}
	m.Resume(id)
	waitStatus(t, m, id, "done")
}
