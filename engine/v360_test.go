package engine

// v360_test.go — v0.36.0 回归: 十倍打磨批次 (引擎性能/健壮性 + HLS 强化)。

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"encoding/json"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestV360_ManifestDebounceCoalesces: 高频路径清单写合并 (A1 钉死 —— 批量
// 导入 N 条此前 N 次全量清单写; 防抖后 ≤窗口数次), 且内容无丢失、删除路径
// 保持同步落盘。
func TestV360_ManifestDebounceCoalesces(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}

	var writes atomic.Int32
	hook := func() { writes.Add(1) }
	manifestWriteHook.Store(&hook)
	t.Cleanup(func() { manifestWriteHook.Store(nil) })

	// 批量建 8 个任务 (deferStart: 不起 worker) —— 旧版 = 8 次全量清单写
	firstID := ""
	for i := 0; i < 8; i++ {
		id, err := m.createTask("f"+itoa(i)+".bin", "f"+itoa(i)+".bin",
			[]Source{{URL: "http://127.0.0.1:1/f" + itoa(i) + ".bin", Label: "X", Kind: "url"}},
			"", 1, 0, false, "", "", time.Time{}, nil, "", true)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			firstID = id
		}
	}
	// 防抖窗口后全部落盘且不丢
	time.Sleep(500 * time.Millisecond)
	raw, err := os.ReadFile(m.manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), "\"id\""); got != 8 {
		t.Fatalf("清单应含全部 8 个任务, got %d", got)
	}
	// 旧版恰好 8 次 (每条一次全量写); 防抖后严格少于 8 即证明合并生效
	// (慢盘上单批次可能跨多个 150ms 窗口, 不设过紧上限)
	if n := writes.Load(); n >= 8 {
		t.Fatalf("8 条批量创建触发 %d 次清单写 (防抖未合并)", n)
	}

	// 同步路径: Remove 立即反映 (不等防抖)
	before := writes.Load()
	m.Remove(firstID)
	if writes.Load() == before {
		t.Fatal("Remove 应同步落盘清单")
	}
	raw, _ = os.ReadFile(m.manifestPath)
	if strings.Contains(string(raw), "\"f0.bin\"") {
		t.Fatal("Remove 后清单不应再含已删任务 (同步落盘失效)")
	}

	// 防抖不破坏清单结构 (可解析)
	var entries []manifestEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatalf("清单损坏: %v", err)
	}
}

// TestV360_HLSCredsPassed: HLS 播放列表/段/key 请求带源凭证与站点认证头
// (A2 钉死 —— 此前 m3u8 请求裸奔, AFD 私有面板 m3u8 / 需 Referer 的站点
// 走不了 HLS)。服务器对全部资源校验 Cookie + 自定义头, 缺任一 → 403。
func TestV360_HLSCredsPassed(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	hs := newHLSServer(4, 256*1024)
	var sawCookie, sawAuth atomic.Bool
	root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ck, cerr := r.Cookie(sessionCookie)
		if cerr != nil || ck.Value != "s360" {
			http.Error(w, "no cookie", http.StatusForbidden)
			return
		}
		sawCookie.Store(true)
		if r.Header.Get("X-Site-Token") != "tok360" {
			http.Error(w, "no site auth", http.StatusForbidden)
			return
		}
		sawAuth.Store(true)
		hs.handler().ServeHTTP(w, r)
	})
	srv := httptest.NewServer(root)
	defer srv.Close()

	dir := tmpDir(t)
	manifest := `[{"id":"hc360","name":"list.ts","out_dir":"` + strings.ReplaceAll(dir, "\\", "\\\\") +
		`","conns":2,"hls":true,"sources":[{"url":"` + hs.m3u8At(srv.URL) +
		`","label":"X","kind":"url","cookie":"afd_session=s360","headers":{"X-Site-Token":"tok360"}}]}]`
	m0, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m0.manifestPath, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if st := findTask(m.States(), "hc360"); st == nil || st.Status != "paused" {
		t.Fatalf("应恢复 paused, got %+v", st)
	}
	m.Resume("hc360")
	waitStatus(t, m, "hc360", "done")
	if !sawCookie.Load() || !sawAuth.Load() {
		t.Fatal("服务器未见到 Cookie/站点头 (凭证未随行)")
	}
	var want []byte
	for _, s := range hs.segments {
		want = append(want, s...)
	}
	got, err := os.ReadFile(filepath.Join(dir, "list.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("成品与源不一致: got %d, want %d", len(got), len(want))
	}
}

// TestV360_HLSSegmentRetry: 单段瞬时失败退避重拉, 不再炸整个任务 (A3 钉死
// —— 旧版任一段失败一次即任务 error, IDM 同场景是段内重试)。
func TestV360_HLSSegmentRetry(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	hs := newHLSServer(4, 256*1024)
	var segFails atomic.Int32
	root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/seg2") && segFails.Add(1) <= 2 {
			http.Error(w, "transient", http.StatusBadGateway)
			return
		}
		hs.handler().ServeHTTP(w, r)
	})
	srv := httptest.NewServer(root)
	defer srv.Close()

	dir := tmpDir(t)
	manifest := `[{"id":"sr360","name":"list.ts","out_dir":"` + strings.ReplaceAll(dir, "\\", "\\\\") +
		`","conns":2,"hls":true,"sources":[{"url":"` + hs.m3u8At(srv.URL) + `","label":"X","kind":"url"}]}]`
	m0, _ := NewManager()
	if err := os.WriteFile(m0.manifestPath, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	m, _ := NewManager()
	m.Resume("sr360")
	st := waitStatus(t, m, "sr360", "done")
	if st.Error != "" {
		t.Fatalf("不应有错误残留: %q", st.Error)
	}
	var want []byte
	for _, s := range hs.segments {
		want = append(want, s...)
	}
	got, err := os.ReadFile(filepath.Join(dir, "list.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("成品与源不一致: got %d, want %d", len(got), len(want))
	}
}

// TestV360_HLSPauseNoErrorMark: 暂停打断在途段不再误标 error (旧版 errStr
// 被记成 "HLS 段 N 下载失败: context canceled", 界面闪红)。
func TestV360_HLSPauseNoErrorMark(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	hs := newHLSServer(8, 256*1024) // 8 段 × 慢速 → 暂停时必然有段在途
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/list") {
			time.Sleep(600 * time.Millisecond) // 慢段
		}
		hs.handler().ServeHTTP(w, r)
	}))
	defer srv.Close()

	m, _ := NewManager()
	id, err := m.StartHLS(hs.m3u8At(srv.URL), "", "", 2, "")
	if err != nil {
		t.Fatal(err)
	}
	// 等"下载中"再暂停 (此时必有在途段请求)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if tv := findTask(m.States(), id); tv != nil && tv.Status == "down" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(400 * time.Millisecond) // 落进在途段窗口
	m.Pause(id)
	time.Sleep(300 * time.Millisecond)
	tv := findTask(m.States(), id)
	if tv == nil {
		t.Fatal("任务应在列表")
	}
	if tv.Status != "paused" {
		t.Fatalf("暂停后应保持 paused, got %s (%s)", tv.Status, tv.Error)
	}
	if tv.Error != "" {
		t.Fatalf("暂停不应产生错误标记: %q", tv.Error)
	}
}

// TestV360_SetRateKeepsTokens: 限速热更保留桶余量 (A4 钉死 —— 旧版重建桶
// tokens=burst, 每次改限速/计划跨边界都白送一个满桶突发)。
func TestV360_SetRateKeepsTokens(t *testing.T) {
	l := NewRateLimiter(1 << 20) // 1MB/s, burst = 1MB
	// 耗尽余量
	if err := l.Wait(t.Context(), 1<<20); err != nil {
		t.Fatal(err)
	}
	l.SetRate(2 << 20) // 热更到 2MB/s
	start := time.Now()
	_ = l.Wait(t.Context(), 2<<20) // 余量 0 → 2MB @2MB/s ≈ 1s
	if elapsed := time.Since(start); elapsed < 800*time.Millisecond {
		t.Fatalf("SetRate 后余量被重置 (白送满桶): 2MB 只用了 %v", elapsed)
	}
}

// TestV360_DiskFullPrecheck: 磁盘余量中途预检 (A5 钉死 —— 剩余空间低于
// 预留线时任务提前报"磁盘空间不足", 不等写满盘把半成品搞坏)。
func TestV360_DiskFullPrecheck(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := bytes.Repeat([]byte("D"), 512*1024)
	srv := httptest.NewServer(&slowRangeServer{payload: payload, delay: 50 * time.Millisecond})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	tiny := func(string) int64 { return 1 << 20 } // 假装只剩 1MB
	diskFreeFnHook.Store(&tiny)
	t.Cleanup(func() { diskFreeFnHook.Store(nil) })

	id, err := m.StartURL(srv.URL+"/big.bin", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, m, id, "error")
	if !strings.Contains(st.Error, "磁盘空间不足") {
		t.Fatalf("应报磁盘空间不足, got: %q", st.Error)
	}
	// 释放钩子 → 手动继续 → 正常完成 (报错路径不影响后续恢复)
	diskFreeFnHook.Store(nil)
	m.Resume(id)
	waitStatus(t, m, id, "done")
}

// TestV360_ServerCardsCache: 服务器卡片 30s 缓存 (v0.36.1 —— 文件库/设置页
// 铺开身份展示后, 卡片数据被多界面共用, 不允许"调用即全量重探")。
// 验证: 首次探测 → 缓存窗口内零新增请求 → Refresh 强制重探 → Login 失效重探。
func TestV360_ServerCardsCache(t *testing.T) {
	useTempConfig(t)
	var checkHits, versionHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/web-auth/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "sess-sc", Path: "/"})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "token": "tok-sc",
			"user": map[string]any{"username": "alice", "nickname": "Alice 的面板", "avatarV": 7},
		})
	})
	mux.HandleFunc("/api/web-auth/check", func(w http.ResponseWriter, r *http.Request) {
		checkHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user": map[string]any{"username": "alice", "nickname": "Alice 的面板", "avatarV": 7},
		})
	})
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		versionHits.Add(1)
		_, _ = w.Write([]byte(`{"version":"3.19.78"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Login(srv.URL, "u", "p"); err != nil {
		t.Fatal(err)
	}
	base := checkHits.Load()

	// 首次调用 → 探测 (check 1 次)
	cards := m.ServerCards()
	if len(cards) != 1 || !cards[0].OK || cards[0].Nickname != "Alice 的面板" {
		t.Fatalf("首次探测结果异常: %+v", cards)
	}
	if !strings.Contains(cards[0].AvatarURL, "/api/web-auth/avatar?v=7") {
		t.Fatalf("avatar URL 拼法异常: %q", cards[0].AvatarURL)
	}
	first := checkHits.Load()
	if first != base+1 {
		t.Fatalf("首次应探测 1 次 check, got %d (基线 %d)", first, base)
	}

	// 缓存窗口内重复调用 → 零新增请求
	for i := 0; i < 3; i++ {
		_ = m.ServerCards()
	}
	if checkHits.Load() != first {
		t.Fatalf("缓存窗口内不应重探: %d → %d", first, checkHits.Load())
	}

	// Refresh → 强制重探
	cards2 := m.ServerCardsRefresh()
	if len(cards2) != 1 || checkHits.Load() != first+1 {
		t.Fatalf("Refresh 应强制重探: hits=%d", checkHits.Load())
	}
	if versionHits.Load() < 2 {
		t.Fatalf("两次探测应各带一次 version 请求, got %d", versionHits.Load())
	}

	// Login 使缓存失效 → 下次调用重探
	if _, err := m.Login(srv.URL, "u", "p"); err != nil {
		t.Fatal(err)
	}
	_ = m.ServerCards()
	if checkHits.Load() != first+2 {
		t.Fatalf("Login 后缓存应失效重探: hits=%d", checkHits.Load())
	}
}

// TestV360_SanitizeWindowsNames: Windows 文件名兼容 (v0.36.2 —— 保留设备名
// 系统级无法创建 (CON/NUL/COM1…), 结尾点/空格被系统静默剥掉导致撞名)。
func TestV360_SanitizeWindowsNames(t *testing.T) {
	cases := []struct{ in, want string }{
		{"con.zip", "_con.zip"},           // 保留设备名 + 扩展名 (首段命中)
		{"CON", "_CON"},                   // 大小写不敏感, 原大小写保留
		{"com1.torrent", "_com1.torrent"}, // COM1
		{"report.txt", "report.txt"},      // 非保留名不动
		{"auxiliary.bin", "auxiliary.bin"}, // 首段非保留名 (auxiliary ≠ AUX)
		{"name.", "name"},                 // 结尾点 → 剥 (系统会静默剥, 提前规整防撞名)
		{"name  ", "name"},                // 结尾空格 → 剥
		{"name . . ", "name"},            // 结尾点/空格交错全剥 (Windows 同语义), 内部保留
		{"...", "download.bin"},           // 全点 → 空兜底
		{"..", "download.bin"},
		{"正常名字.zip", "正常名字.zip"}, // 中文不动
		{"nul", "_nul"},                   // NUL 设备
	}
	for _, tc := range cases {
		if got := sanitizeFileName(tc.in); got != tc.want {
			t.Errorf("sanitizeFileName(%q) = %q, 期望 %q", tc.in, got, tc.want)
		}
	}
}
