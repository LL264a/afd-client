package engine

// e2e_blindspots_test.go — v0.33.0: E2E 盲区旅程补齐 (全盘扫描子代理列出
// 的 5 条未覆盖链路)。每条 = 一个"从未被任何测试走过的用户旅程":
//
//   ① 零字节文件全链路 — 探测全失败 → 降单流 → done → 0 字节在盘 →
//     重启仍 done (restoredDone 对 size=0 的兜底)
//   ② 落盘失败旅程 — 写盘 (磁盘满/路径被占) → error → RemoveEx 两种
//     deleteFile 的清理断言 (v0.32.0 writeErr 分诊路径)
//   ③ 并发批量重复导入 — 同 URL×2 + 镜像×2 并发创建 → outPath 两两
//     不同 (createMu 串行化 + auto-rename), 内容逐字节一致
//   ④ 会话过期旅程 — 401 → session:expired 回调只发一次 (v0.33.0 去重)
//     → 重新登录 → 断点续传到完成
//   ⑤ 改名 × 活动任务联动 — RenameLocalFile 拒绝未完成任务 (down/paused
//     都拒), done 放行且文件真实改名 (v0.31.0 语义钉死)

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// emptyFileServer: 0 字节文件的"真实"服务器 —— Range 请求 416 (RFC: 空文件
// 无可满足范围, Go ServeContent 同款), 裸 HEAD 200 + Content-Length: 0
// (probeHeadPlain 因无有效 Content-Length 报错), 裸 GET 200 空体。
type emptyFileServer struct{ hits atomic.Int64 }

func (s *emptyFileServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Range") != "" {
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusOK)
		return
	}
	s.hits.Add(1)
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusOK)
}

// TestE2E_BlindSpot1_ZeroByteFile: 零字节文件全链路。
func TestE2E_BlindSpot1_ZeroByteFile(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	srv := httptest.NewServer(&emptyFileServer{})
	defer srv.Close()

	m1, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	dir := tmpDir(t)
	_ = m1.SetDownloadDir(dir)
	id, err := m1.StartURL(srv.URL+"/empty.bin", dir, 2)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	waitStatus(t, m1, id, "done")
	// 0 字节文件在盘
	fi, err := os.Stat(filepath.Join(dir, "empty.bin"))
	if err != nil {
		t.Fatalf("成品文件应在盘: %v", err)
	}
	if fi.Size() != 0 {
		t.Fatalf("文件应 0 字节, got %d", fi.Size())
	}

	// 重启仍 done (size=0 的 restoredDone 兜底)
	m2, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	restored := findTask(m2.States(), id)
	if restored == nil || restored.Status != "done" {
		t.Fatalf("重启后 0 字节任务应保留 done, got %+v", restored)
	}
}

// TestE2E_BlindSpot2_WriteFailureCleanup: 落盘失败 → error → RemoveEx 清理。
// outDir 位置被一个**文件**占住 → chunkWriter 的 MkdirAll/OpenFile 必败
// (磁盘满/权限坏同一条 writeErr 错误路径; 目标文件不存在, 不会被
// resolveConflict 改名绕开)。
func TestE2E_BlindSpot2_WriteFailureCleanup(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := bytes.Repeat([]byte{0x5A}, 1<<20)
	srv := httptest.NewServer(&slowRangeServer{payload: payload, delay: 20 * time.Millisecond})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	_ = m.SetAutoRetryMax(0) // 关自动重试, 时序确定
	restore := speedup()     // 6 轮重试的段间退避 (1+2+…+7s) 压到毫秒级
	defer restore()
	dir := tmpDir(t)
	_ = m.SetDownloadDir(dir)
	// 目标 outDir 是普通文件 → 写盘必败且无法绕开
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(srv.URL+"/blocked.bin", blocker, 2)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	waitStatus(t, m, id, "error")
	tv := findTask(m.States(), id)
	if tv == nil {
		t.Fatal("error 任务应在列表")
	}
	if !strings.Contains(tv.Error, "重试") {
		t.Fatalf("错误信息应来自分段重试耗尽, got %q", tv.Error)
	}

	// RemoveEx(false): 任务消失, 占位文件保留
	if err := m.RemoveEx(id, false); err != nil {
		t.Fatalf("RemoveEx(false): %v", err)
	}
	if findTask(m.States(), id) != nil {
		t.Fatal("RemoveEx 后任务应消失")
	}
	if _, err := os.Stat(blocker); err != nil {
		t.Fatalf("deleteFile=false 不应动磁盘: %v", err)
	}
	// RemoveEx(true): error 任务删除链路不炸、清单干净
	id2, err := m.StartURL(srv.URL+"/blocked2.bin", blocker, 2)
	if err != nil {
		t.Fatalf("重加: %v", err)
	}
	waitStatus(t, m, id2, "error")
	if err := m.RemoveEx(id2, true); err != nil {
		t.Fatalf("RemoveEx(true): %v", err)
	}
	if findTask(m.States(), id2) != nil {
		t.Fatal("RemoveEx(true) 后任务应消失")
	}
}

// TestE2E_BlindSpot3_ConcurrentDuplicateImport: 并发批量重复导入 —
// 同 URL×2 + 镜像×2 → outPath 两两不同, 内容逐字节一致。
func TestE2E_BlindSpot3_ConcurrentDuplicateImport(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 1<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	// 两台服务器同一内容同一路径 (镜像), 文件名相同 → 冲突改名必须发生
	mk := func() *httptest.Server {
		return httptest.NewServer(&slowRangeServer{payload: payload, delay: 30 * time.Millisecond})
	}
	s1, s2 := mk(), mk()
	defer s1.Close()
	defer s2.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	dir := tmpDir(t)
	_ = m.SetDownloadDir(dir)
	urls := []string{
		s1.URL + "/dup.bin", s1.URL + "/dup.bin", // 同 URL ×2
		s2.URL + "/dup.bin", s2.URL + "/dup.bin", // 镜像 ×2
	}
	results := m.StartURLBatch(urls, dir, 2)
	ids := map[string]bool{}
	for i, r := range results {
		if r.Err != "" {
			t.Fatalf("第 %d 条 (%s) 创建失败: %s", i, r.URL, r.Err)
		}
		ids[r.ID] = true
	}
	if len(ids) != 4 {
		t.Fatalf("应创建 4 个任务, got %d 个唯一 id", len(ids))
	}
	// 等全部完成
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		all := true
		for _, s := range m.States() {
			if ids[s.ID] && s.Status != "done" {
				all = false
				break
			}
		}
		if all {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	// outPath 两两不同 + 内容逐字节一致
	paths := map[string]bool{}
	for _, s := range m.States() {
		if !ids[s.ID] {
			continue
		}
		if s.Status != "done" {
			t.Fatalf("任务 %s 状态 = %s, 期望 done", s.ID, s.Status)
		}
		if paths[s.Path] {
			t.Fatalf("outPath 冲突 (createMu 失效): %s", s.Path)
		}
		paths[s.Path] = true
		got, err := os.ReadFile(s.Path)
		if err != nil {
			t.Fatalf("读 %s: %v", s.Path, err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("%s 内容与源不一致 (交错写坏特征): got %d 字节", s.Path, len(got))
		}
	}
	if len(paths) != 4 {
		t.Fatalf("应有 4 个不同产物路径, got %d", len(paths))
	}
}

// authPanel: 假 AFD 面板 — 登录发会话 cookie (历史会话保持有效, 与真实
// 服务端一致), 文件端点校验会话; cutAfter = 请求计数闸 (第 N 个请求起一律
// 401, 模拟"中途会话失效"且无建任务/触发时序竞态), 0 = 不设闸。
type authPanel struct {
	payload  []byte
	cutAfter atomic.Int64
	hits     atomic.Int64
	sessGen  atomic.Int64 // 登录计数
	valid    atomic.Int64 // 有效会话位图 (bit n = sess-n 有效)
}

func (p *authPanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/api/web-auth/login":
		n := p.sessGen.Add(1)
		p.valid.Add(1 << n)
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: fmt.Sprintf("sess-%d", n)})
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "token": fmt.Sprintf("tok-%d", n)})
	case r.URL.Path == "/f.bin":
		if lim := p.cutAfter.Load(); lim > 0 && p.hits.Add(1) > lim {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		ck, err := r.Cookie(sessionCookie)
		n := int64(0)
		if err == nil {
			fmt.Sscanf(ck.Value, "sess-%d", &n)
		}
		if n == 0 || p.valid.Load()&(1<<n) == 0 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		total := int64(len(p.payload))
		start, end := int64(0), total-1
		if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
			parts := strings.SplitN(strings.TrimPrefix(rng, "bytes="), "-", 2)
			fmt.Sscanf(parts[0], "%d", &start)
			if len(parts) == 2 && parts[1] != "" {
				fmt.Sscanf(parts[1], "%d", &end)
			}
			if end >= total {
				end = total - 1
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(p.payload[start : end+1])
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", total))
		_, _ = w.Write(p.payload)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// TestE2E_BlindSpot4_SessionExpiry: 401 → session:expired 一次 → 重新登录 →
// 断点续传到完成。
// 触发方式: 面板请求计数闸 (前 3 个请求放行 = 探测 + 2 段, 之后一律 401)
// —— 从建任务起就注定中途过期, 无轮询/开关时序竞态。
func TestE2E_BlindSpot4_SessionExpiry(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 8<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	panel := &authPanel{payload: payload}
	srv := httptest.NewServer(panel)
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	_ = m.SetAutoRetryMax(0)
	_ = m.SetChunkMB(1) // 8MB → 8 段, 前 2 段成功后断供
	restore := speedup() // 401 重试退避 (1+2+…+7s≈27s) 压到毫秒级, 时序可控
	defer restore()
	calls := 0
	m.SetOnUnauthorized(func() { calls++ })
	_, lerr := m.Login(srv.URL, "u", "p")
	if lerr != nil {
		t.Fatalf("Login: %v", lerr)
	}
	if m.Unauthorized() {
		t.Fatal("刚登录不应是过期态")
	}

	dir := tmpDir(t)
	_ = m.SetDownloadDir(dir)
	// 预先布闸: 探测 (1) + 首 2 段 (2,3) 放行, 之后全部 401
	panel.cutAfter.Store(3)
	// afd 源 (带登录会话凭证; SessionView 故意不含凭据, 白盒取 client 会话)
	sess := m.cl.session()
	src := Source{URL: srv.URL + "/f.bin", Label: "P1", Kind: "afd",
		Cookie: sess.Cookie, Token: sess.Token}
	id, err := m.StartMultiTask("sess.bin", []Source{src}, dir, 2)
	if err != nil {
		t.Fatalf("StartMultiTask: %v", err)
	}
	waitStatus(t, m, id, "error")
	// 过期前确实拿到了 2 段 (断点在盘, 续传才有意义)
	tv := findTask(m.States(), id)
	if tv == nil || tv.Done < 2<<20 {
		t.Fatalf("过期前应有 2 段进度, got %+v", tv)
	}
	if !m.Unauthorized() {
		t.Fatal("401 后应进入过期态")
	}
	time.Sleep(300 * time.Millisecond) // 等 worker 的其余 401 落地
	if calls != 1 {
		t.Fatalf("session:expired 回调应只发一次, got %d", calls)
	}

	// 重新登录 (撤闸) → Resume → 断点续传到完成
	panel.cutAfter.Store(0)
	if _, err := m.Login(srv.URL, "u", "p"); err != nil {
		t.Fatalf("重新登录: %v", err)
	}
	if m.Unauthorized() {
		t.Fatal("重新登录后应清过期态")
	}
	m.Resume(id)
	fin := waitStatus(t, m, id, "done")
	if fin.Done != int64(len(payload)) {
		t.Fatalf("续传到完成: done %d ≠ %d", fin.Done, len(payload))
	}
	got, err := os.ReadFile(filepath.Join(dir, "sess.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("会话过期续传后文件内容不一致")
	}
}

// TestE2E_BlindSpot5_RenameVsActiveTask: 改名 × 活动任务联动 —
// down/paused 都拒绝, done 放行且文件真实改名 (v0.31.0 钉回归)。
func TestE2E_BlindSpot5_RenameVsActiveTask(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := bytes.Repeat([]byte{0x33}, 1<<20)
	srv := httptest.NewServer(&slowRangeServer{payload: payload, delay: 120 * time.Millisecond})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	dir := tmpDir(t)
	_ = m.SetDownloadDir(dir)
	id, err := m.StartURL(srv.URL+"/rename.bin", dir, 2)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	waitStatus(t, m, id, "down")

	// ① 下载中: 拒绝
	outPath := filepath.Join(dir, "rename.bin")
	if err := m.RenameLocalFile(outPath, "renamed.bin"); err == nil {
		t.Fatal("① 下载中的任务应拒绝改名")
	}
	// ② 暂停: 同样拒绝 (活动任务 = 非 done)
	m.Pause(id)
	waitStatus(t, m, id, "paused")
	if err := m.RenameLocalFile(outPath, "renamed.bin"); err == nil {
		t.Fatal("② 暂停中的任务应拒绝改名")
	}
	// 断点仍在旧名 (改名被拒, 状态文件不动)
	if _, err := os.Stat(outPath + stateSuffix); err != nil {
		t.Fatalf("② 断点状态文件应保留旧名: %v", err)
	}
	// ③ 完成后放行且真实改名
	m.Resume(id)
	tv := waitStatus(t, m, id, "done")
	if err := m.RenameLocalFile(tv.Path, "renamed.bin"); err != nil {
		t.Fatalf("③ done 任务应放行改名: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "renamed.bin")); err != nil {
		t.Fatalf("③ 改名产物应在盘: %v", err)
	}
	if _, err := os.Stat(tv.Path); !os.IsNotExist(err) {
		t.Fatal("③ 旧名文件应消失")
	}
	// 路径逃逸名字不报错也不逃逸 —— sanitizeFileName 把分隔符换下划线
	// ("..\evil" → ".._evil"), 新名字仍落在原目录 (v0.31.0 消毒语义钉死)
	if err := m.RenameLocalFile(filepath.Join(dir, "renamed.bin"), "..\\evil"); err != nil {
		t.Fatalf("消毒名字应放行: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".._evil")); err != nil {
		t.Fatalf("消毒后产物应在原目录: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), ".._evil")); err == nil {
		t.Fatal("消毒名字不得逃出下载目录")
	}
}
