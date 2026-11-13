package engine

// v355_test.go — v0.35.5 回归: 第五轮全盘扫描 (引擎 P1/P2 收口)。
//
//  1. rebuildHLS 失败早退收尾 (P1: pump 已置 running+占槽, 旧版直接 return
//     → running/slotHeld 永久残留, 手动继续/自动重试卡死, 槽位泄漏)
//  2. 登录成功回挂活跃任务源凭证 (reattachSources 此前只在清单恢复时调)
//  3. maybeAfterDone 补 probing/scheduled/待重试 (防"任务没跑完就关机")
//  4. 降级单流短收守卫 (探测全失败 size=0 → CL 回填, 防半截文件标完成)
//  5. FTP 源挂全局限速桶
//  6. pump→launch 窗口 Pause 不再被 launch 复位

import (
	"bytes"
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

// waitSlotFree: 轮询等待槽位归还 (rebuildHLS 失败路径的 errStr 落地与
// running/slotHeld 清理隔着几行代码, 一次性断言会撞上中间态)。
func waitSlotFree(t *testing.T, m *Manager, id string, window time.Duration) {
	t.Helper()
	deadline := time.Now().Add(window)
	for time.Now().Before(deadline) {
		tk := m.task(id)
		if tk == nil {
			t.Fatal("任务不存在")
		}
		tk.mu.Lock()
		running, held := tk.running, tk.slotHeld
		tk.mu.Unlock()
		m.mu.Lock()
		active := m.active
		m.mu.Unlock()
		if !running && !held && active == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("槽位 %s 内未归还 (running/slotHeld/m.active 残留)", window)
}

// TestV355_HLSRebuildFailReleasesSlot: HLS 恢复任务播放列表拉取失败 → error
// 落地后槽位归还、手动继续可用 (P1 钉死: 旧版 launch 早退不清 running/slotHeld,
// requestStart 命中 running==true 只记 resumeReq —— 无 worker 可消费, 任务僵尸)。
func TestV355_HLSRebuildFailReleasesSlot(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	hs := newHLSServer(4, 256*1024)
	var plReqs atomic.Int32
	root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/list.m3u8" && plReqs.Add(1) == 1 {
			http.Error(w, "playlist gone", http.StatusNotFound)
			return
		}
		hs.handler().ServeHTTP(w, r)
	})
	srv := httptest.NewServer(root)
	defer srv.Close()

	dir := tmpDir(t)
	manifest := `[{"id":"h355","name":"list.ts","out_dir":"` + strings.ReplaceAll(dir, "\\", "\\\\") +
		`","conns":2,"hls":true,"sources":[{"url":"` + hs.m3u8At(srv.URL) + `","label":"X","kind":"url"}]}]`
	m0, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m0.manifestPath, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	chunks := make([]string, 4)
	for i := range chunks {
		d := "false"
		if i < 2 {
			d = "true"
		}
		chunks[i] = `{"start":` + itoa(i) + `,"end":` + itoa(i) + `,"done":` + d + `}`
	}
	state := `{"size":0,"chunks":[` + strings.Join(chunks, ",") + `]}`
	outPath := filepath.Join(dir, "list.ts")
	if err := os.WriteFile(outPath+stateSuffix, []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
	var partial []byte
	for i := 0; i < 2; i++ {
		partial = append(partial, hs.segments[i]...)
	}
	if err := os.WriteFile(outPath, partial, 0o644); err != nil {
		t.Fatal(err)
	}

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if st := findTask(m.States(), "h355"); st == nil || st.Status != "paused" {
		t.Fatalf("应恢复 paused, got %+v", st)
	}

	// 第一次继续 → rebuildHLS 404 → error 落地
	m.Resume("h355")
	waitStatus(t, m, "h355", "error")

	// 核心断言: 不留僵尸 —— running/slotHeld 清掉, m.active 归零
	waitSlotFree(t, m, "h355", 3*time.Second)

	// 手动继续不再死路: 播放列表第 2 次请求放行 → 续传完成
	m.Resume("h355")
	waitStatus(t, m, "h355", "done")

	var want []byte
	for _, s := range hs.segments {
		want = append(want, s...)
	}
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("续传成品与源不一致: got %d 字节, 期望 %d", len(got), len(want))
	}
}

// TestV355_LoginRefreshesTaskCreds: 登录成功后存量任务的 afd 源凭证回挂
// (P1 钉死: 旧版 reattachSources 只在清单恢复时调 —— 会话过期→重新登录后,
// 已有任务仍带旧 Cookie, 401 循环直至源停用, 只能删任务重加)。
func TestV355_LoginRefreshesTaskCreds(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	// 单源反复失败会吃满指数退避 (1+2+..+6 ≈ 21s), 测试内调小 (v170 同款)
	oldB, oldG := chunkRetryBackoff.Load(), chunkRetryGap.Load()
	chunkRetryBackoff.Store(int64(5 * time.Millisecond))
	chunkRetryGap.Store(int64(5 * time.Millisecond))
	t.Cleanup(func() {
		chunkRetryBackoff.Store(oldB)
		chunkRetryGap.Store(oldG)
	})

	payload := bytes.Repeat([]byte("afd355-"), 32*1024) // 224KB
	var seq atomic.Int32
	var cur atomic.Value // string: 当前有效会话
	var open atomic.Bool // false = 服务器拒绝一切下载 (模拟故障期)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/web-auth/login", func(w http.ResponseWriter, r *http.Request) {
		n := seq.Add(1)
		s := fmt.Sprintf("sess-%d", n)
		cur.Store(s)
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: s, Path: "/"})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "token": fmt.Sprintf("tok-%d", n)})
	})
	mux.HandleFunc("/api/files/download", func(w http.ResponseWriter, r *http.Request) {
		ck, err := r.Cookie(sessionCookie)
		if !open.Load() || err != nil || ck.Value != cur.Load().(string) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.ServeContent(w, r, "f.bin", time.Time{}, bytes.NewReader(payload))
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
	m.mu.Lock()
	srvC := m.conf.currentServer()
	m.mu.Unlock()
	cookie1, token1 := srvC.Cookie, srvC.Token

	// 旧会话期创建的任务 (凭证 = sess-1), 下载端点 401 → 任务 error 落地
	dlURL := srv.URL + "/api/files/download?name=f.bin"
	id, err := m.createTask("f.bin", "f.bin",
		[]Source{{URL: dlURL, Label: "X", Kind: "afd", Cookie: cookie1, Token: token1}},
		"", 1, int64(len(payload)), false, "", "", time.Time{}, nil, "", false)
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, m, id, "error")

	// 重新登录 → 会话轮换为 sess-2 + 任务源凭证回挂
	if _, err := m.Login(srv.URL, "u", "p"); err != nil {
		t.Fatal(err)
	}
	tk := m.task(id)
	tk.mu.Lock()
	gotCookie, gotToken := tk.sources[0].src.Cookie, tk.sources[0].src.Token
	tk.mu.Unlock()
	if !strings.Contains(gotCookie, "sess-2") || strings.Contains(gotCookie, "sess-1") || gotToken != "tok-2" {
		t.Fatalf("凭证未回挂: cookie=%q token=%q, 期望 sess-2/tok-2", gotCookie, gotToken)
	}

	// 服务器恢复 (只认 sess-2) → 继续任务 → 用新凭证下载完成
	open.Store(true)
	m.Resume(id)
	waitStatus(t, m, id, "done")
	got, err := os.ReadFile(tk.outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("成品不一致: got %d 字节, 期望 %d", len(got), len(payload))
	}
}

// TestV355_AfterDoneWaitsUnstartedWork: maybeAfterDone 的 blocked 判定补
// probing / scheduled / 待自动重试 (P1 钉死: 旧版定时任务还没开始跑,
// "完成后关机/退出"就触发了; 探测中的任务同理)。
func TestV355_AfterDoneWaitsUnstartedWork(t *testing.T) {
	useTempConfig(t)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetAfterDone("exit"); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Int32
	m.SetOnAllDone(func(string) { fired.Add(1) })

	id, err := m.createTask("p.bin", "p.bin",
		[]Source{{URL: "http://127.0.0.1:1/x", Label: "X", Kind: "url"}},
		"", 1, 0, false, "", "", time.Time{}, nil, "", true) // deferStart: 纯态任务
	if err != nil {
		t.Fatal(err)
	}
	tk := m.task(id)
	// 已完成任务垫底 (不挡判定), 被测任务盖在它上面
	tk.mu.Lock()
	tk.chunks = []chunk{{start: 0, end: 3, done: true}}
	tk.mu.Unlock()

	// notFired: 200ms 内不应触发 (blocked 时 fn 永远不会 go 出去)
	notFired := func(stage string) {
		time.Sleep(200 * time.Millisecond)
		if n := fired.Load(); n != 0 {
			t.Fatalf("%s: 不应触发完成后动作, 实发 %d 次", stage, n)
		}
	}
	arm := func() {
		fired.Store(0)
		m.afterDoneFired.Store(false)
		m.maybeAfterDone()
	}

	// 1) probing: 任务先行入列、探测未定型
	tk.mu.Lock()
	tk.probing = true
	tk.mu.Unlock()
	arm()
	notFired("probing")

	// 2) scheduled: 定时未到且从未开始
	tk.mu.Lock()
	tk.probing = false
	tk.startAt = time.Now().Add(time.Hour)
	tk.mu.Unlock()
	arm()
	notFired("scheduled")

	// 3) error + 待自动重试: 下一轮会回来干活
	tk.mu.Lock()
	tk.startAt = time.Time{}
	tk.startedAt = time.Now() // 脱离 scheduled 语义
	tk.errStr = "boom"
	tk.retryAt = time.Now().Add(time.Minute)
	tk.mu.Unlock()
	arm()
	notFired("error-pending-retry")

	// 4) 终态失败 (重试耗尽): 不挡判定 → 触发
	tk.mu.Lock()
	tk.retryAt = time.Time{}
	tk.mu.Unlock()
	arm()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && fired.Load() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if fired.Load() != 1 {
		t.Fatal("终态失败应放行完成后动作")
	}
}

// TestV355_StreamShortReadNeverDone: 单流半截不标完成 (契约钉死 —— 服务器
// 带 Content-Length 提前断流, streamWorker 反复短收直至 error; 服务器恢复
// 后继续可完整拉取, size 以实收回填)。分段路径 (fetchRange) 已有
// delivered<want 守卫, 本条钉的是单流降级路径 (t.size=0 时调用方校验够不着)。
func TestV355_StreamShortReadNeverDone(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	oldB, oldG := chunkRetryBackoff.Load(), chunkRetryGap.Load()
	chunkRetryBackoff.Store(int64(5 * time.Millisecond))
	chunkRetryGap.Store(int64(5 * time.Millisecond))
	t.Cleanup(func() {
		chunkRetryBackoff.Store(oldB)
		chunkRetryGap.Store(oldG)
	})

	payload := bytes.Repeat([]byte("S355-"), 13*1024) // 65KB
	var full atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/f.bin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
		if full.Load() {
			_, _ = w.Write(payload)
		} else {
			_, _ = w.Write(payload[:len(payload)/2]) // 带正确 CL 却只发一半 → 断
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.createTask("f.bin", "f.bin",
		[]Source{{URL: srv.URL + "/f.bin", Label: "X", Kind: "url"}},
		"", 1, 0, true, "", "", time.Time{}, nil, "", false) // stream = 单流降级形态
	if err != nil {
		t.Fatal(err)
	}
	// 半截反复重试 → 必须落 error (绝不能是 done)
	st := waitStatus(t, m, id, "error")
	if !strings.Contains(st.Error, "短收") && !strings.Contains(st.Error, "EOF") &&
		!strings.Contains(st.Error, "unexpected") {
		t.Logf("错误文案: %q", st.Error)
	}

	full.Store(true)
	m.Resume(id)
	st = waitStatus(t, m, id, "done")
	if st.Size != int64(len(payload)) {
		t.Fatalf("完成 size 应回填为实收 %d, got %d", len(payload), st.Size)
	}
	tk := m.task(id)
	got, err := os.ReadFile(tk.outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("成品是半截文件: got %d 字节, 期望 %d", len(got), len(payload))
	}
}

// TestV355_FTPObeysRateLimit: FTP 源挂全局限速桶 (P2 钉死 —— v0.35.5 前
// FTP 完全绕过限速, 限速开着照样满速)。4MB @ 1MB/s: burst=1MB 首段免费,
// 其后 3MB 线性放行 → 全程 ≈3s; 旧版回环满速 <1s。
func TestV355_FTPObeysRateLimit(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	const size = 4 << 20
	f := startFakeFTPSrv(t, size, 0)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetSpeedLimitMBps(1); err != nil {
		t.Fatal(err)
	}
	dir := tmpDir(t)
	_ = m.SetDownloadDir(dir)
	start := time.Now()
	id, err := m.StartURL("ftp://u:p@"+f.addr()+"/pub/x.bin", dir, 8)
	if err != nil {
		t.Fatalf("StartURL(ftp): %v", err)
	}
	st := waitTask(t, m, id, 60*time.Second)
	elapsed := time.Since(start)
	if st.Status != "done" {
		t.Fatalf("任务应完成, got %s (%s)", st.Status, st.Error)
	}
	if elapsed < 2200*time.Millisecond {
		t.Fatalf("FTP 4MB @1MB/s 只用了 %v —— 限速没生效 (FTP 绕过桶)", elapsed)
	}
	if elapsed > 20*time.Second {
		t.Fatalf("过度等待: %v", elapsed)
	}
	// 内容一致性 (rateWriter 中插计量不吞字节)
	got, err := os.ReadFile(filepath.Join(dir, "x.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, f.payload) {
		t.Fatalf("成品与源不一致: got %d 字节, 期望 %d", len(got), len(f.payload))
	}
}

// TestV355_WindowPauseSurvivesLaunch: 授予→launch 临界区之间的用户暂停不被
// 复活 (P2 钉死: pauseSeq 世代守卫 —— 旧版 launch 无条件 paused=false,
// 用户在窗口里按的暂停被抹掉, worker 照常起跑)。窗口用 HLS 重建的慢播放
// 列表制造 (真实场景最长可 20s, 非常容易撞)。
func TestV355_WindowPauseSurvivesLaunch(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	hs := newHLSServer(4, 256*1024)
	var m3u8Reqs atomic.Int32
	release := make(chan struct{}) // 第一次 m3u8 请求挂住, 模拟慢播放列表
	root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/list.m3u8" && m3u8Reqs.Add(1) == 1 {
			<-release
		}
		hs.handler().ServeHTTP(w, r)
	})
	srv := httptest.NewServer(root)
	defer srv.Close()
	// 失败路径兜底: t.Fatal 走 Goexit 时 srv.Close 会等挂死的 m3u8 请求,
	// 造成整个测试超时 —— 提前放行
	defer func() { select { case <-release: default: close(release) } }()

	dir := tmpDir(t)
	manifest := `[{"id":"w355","name":"list.ts","out_dir":"` + strings.ReplaceAll(dir, "\\", "\\\\") +
		`","conns":2,"hls":true,"sources":[{"url":"` + hs.m3u8At(srv.URL) + `","label":"X","kind":"url"}]}]`
	m0, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m0.manifestPath, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	state := `{"size":0,"chunks":[{"start":0,"end":0,"done":false},{"start":1,"end":1,"done":false},` +
		`{"start":2,"end":2,"done":false},{"start":3,"end":3,"done":false}]}`
	outPath := filepath.Join(dir, "list.ts")
	if err := os.WriteFile(outPath+stateSuffix, []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if st := findTask(m.States(), "w355"); st == nil || st.Status != "paused" {
		t.Fatalf("应恢复 paused, got %+v", st)
	}
	tk := m.task("w355")

	// 后台继续 → 槽位授予 (slotHeld=true; requestStart 不置 running ——
	// 那要等 launch 临界区, 窗口内看不到) → rebuildHLS 挂在慢播放列表上
	go m.Resume("w355")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		held := tk.slotHeld
		m.mu.Unlock()
		if held {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	m.mu.Lock()
	held := tk.slotHeld
	m.mu.Unlock()
	if !held {
		t.Fatal("槽位未授予 (rebuildHLS 未进入)")
	}

	// 窗口内按暂停 (pauseSeq +1) → 放行播放列表 → 守卫应拦下起跑
	m.Pause("w355")
	close(release)
	waitSlotFree(t, m, "w355", 5*time.Second)
	if st := findTask(m.States(), "w355"); st.Status != "paused" {
		t.Fatalf("窗口暂停后应保持 paused, got %s (暂停被复活)", st.Status)
	}

	// 手动继续 → 正常下载完成 (世代重新快照, 不再拦)
	m.Resume("w355")
	waitStatus(t, m, "w355", "done")
	var want []byte
	for _, s := range hs.segments {
		want = append(want, s...)
	}
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("成品与源不一致: got %d 字节, 期望 %d", len(got), len(want))
	}
}

// TestV355_ImportWriteFailHonest: 导入落盘失败如实报错, 计数不虚高
// (P2 钉死: 旧版 writeFileAtomic 失败仍 n++, "导入 8 条"实际落盘 3 条)。
func TestV355_ImportWriteFailHonest(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	imp := filepath.Join(t.TempDir(), "import.json")
	body := `[{"id":"i355a","name":"a.bin","sources":[{"url":"http://x/a.bin","kind":"url"}]},` +
		`{"id":"i355b","name":"b.bin","sources":[{"url":"http://x/b.bin","kind":"url"}]}]`
	if err := os.WriteFile(imp, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	// 第 2 条写入前把清单路径换成目录 → writeFileAtomic 必败
	origPath := m.manifestPath
	n, err := m.ImportTasksFrom(imp) // 先验证正常导入语义 (2 条)
	if err != nil || n != 2 {
		t.Fatalf("基线导入应 2 条成功, got n=%d err=%v", n, err)
	}
	// 清空重来 (删掉基线清单), 再测失败路径
	if err := os.Remove(origPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(origPath, 0o755); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if rmErr := os.RemoveAll(origPath); rmErr != nil {
			t.Logf("清理失败: %v", rmErr)
		}
	}()
	n, err = m.ImportTasksFrom(imp)
	if err == nil {
		t.Fatal("落盘失败应报错")
	}
	if n != 0 {
		t.Fatalf("失败导入的计数不应虚高, got n=%d", n)
	}
}

// TestV355_LoginBadBodyRejected: 200 但响应体不是 JSON → 显式报错
// (P2 钉死: 旧版静默吞解码错误, token 缺失仅靠 cookie 续命)。
func TestV355_LoginBadBodyRejected(t *testing.T) {
	useTempConfig(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/web-auth/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "sess-x", Path: "/"})
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>blocked by middlebox</html>"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Login(srv.URL, "u", "p")
	if err == nil {
		t.Fatal("200 + 非 JSON 响应体应报错 (旧版静默成功)")
	}
	if !strings.Contains(err.Error(), "登录响应解析失败") {
		t.Fatalf("错误文案不含解析失败: %v", err)
	}
}

// TestV355_StateWriteFailLogged: 断点写盘失败记入任务日志 (不再静默)。
func TestV355_StateWriteFailLogged(t *testing.T) {
	useTempConfig(t)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	dir := tmpDir(t) // 确定存在的目录 (useTempDownloadDir 的目录可能未落盘)
	_ = m.SetDownloadDir(dir)
	id, err := m.createTask("f.bin", "f.bin",
		[]Source{{URL: "http://127.0.0.1:1/f.bin", Label: "X", Kind: "url"}},
		dir, 1, 4096, false, "", "", time.Time{}, nil, "", true) // deferStart
	if err != nil {
		t.Fatal(err)
	}
	tk := m.task(id)
	// createTask 已落初始状态文件 → 先摘掉再占位成目录
	// (目录占位 → 写入必败: tmp 能建, rename/覆盖写都失败)
	if err := os.Remove(tk.outPath + stateSuffix); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tk.outPath+stateSuffix, 0o755); err != nil {
		t.Fatalf("构造状态目录失败: %v", err)
	}
	defer os.RemoveAll(tk.outPath + stateSuffix)
	tk.saveState()
	found := false
	for _, line := range tk.Logs() {
		if strings.Contains(line, "断点状态写入失败") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("任务日志应记录断点写盘失败, got %v", tk.Logs())
	}
}

// TestV355_SplitProgressPrefixCapped: 尾段追加受 maxChunks 闸 (对齐
// splitChunk/shrinkPending) —— 到闸保留原段整体待重拉 (前缀已落盘, 重拉
// 幂等), 绝不丢尾段。
func TestV355_SplitProgressPrefixCapped(t *testing.T) {
	useTempConfig(t)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.createTask("f.bin", "f.bin",
		[]Source{{URL: "http://127.0.0.1:1/f.bin", Label: "X", Kind: "url"}},
		"", 1, 0, false, "", "", time.Time{}, nil, "", true) // deferStart
	if err != nil {
		t.Fatal(err)
	}
	tk := m.task(id)
	tk.mu.Lock()
	tk.chunks = make([]chunk, maxChunks)
	for i := range tk.chunks {
		tk.chunks[i] = chunk{start: int64(i), end: int64(i), done: true}
	}
	tk.chunks[maxChunks-1] = chunk{start: 1000, end: 1009, done: false}
	tk.mu.Unlock()

	got := tk.splitProgressPrefix(maxChunks-1, chunk{start: 1000, end: 1009}, 4, "X")
	if got != -1 {
		t.Fatalf("到闸应返回 -1, got %d", got)
	}
	tk.mu.Lock()
	if len(tk.chunks) != maxChunks {
		t.Fatalf("段数不应越闸: %d", len(tk.chunks))
	}
	last := tk.chunks[maxChunks-1]
	tk.mu.Unlock()
	if last.done || last.start != 1000 || last.end != 1009 {
		t.Fatalf("到闸应保留原段待重拉, got %+v", last)
	}

	// 对照: 未到闸时正常拆分 (前缀 done + 尾段入表)
	tk.mu.Lock()
	tk.chunks = tk.chunks[:maxChunks-1]
	tk.mu.Unlock()
	got = tk.splitProgressPrefix(maxChunks-2, chunk{start: 1000, end: 1009}, 4, "X")
	if got < 0 {
		t.Fatalf("未到闸应正常拆分, got %d", got)
	}
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if len(tk.chunks) != maxChunks || !tk.chunks[maxChunks-2].done {
		t.Fatalf("拆分结果异常: len=%d done=%v", len(tk.chunks), tk.chunks[maxChunks-2].done)
	}
	tail := tk.chunks[got]
	if tail.start != 1004 || tail.end != 1009 || tail.done {
		t.Fatalf("尾段应为 [1004,1009] 未完成, got %+v", tail)
	}
}

// TestV355_HLSKeyCacheCapped: key 缓存 256 条上限整体清空 (无界增长封口)。
func TestV355_HLSKeyCacheCapped(t *testing.T) {
	for i := 0; i < 300; i++ {
		hlsKeyCache.put(fmt.Sprintf("k%d", i), []byte{byte(i)})
	}
	if _, ok := hlsKeyCache.get("k0"); ok {
		t.Fatal("超限后旧 key 应被清空")
	}
	if k, ok := hlsKeyCache.get("k299"); !ok || len(k) != 1 {
		t.Fatal("最新 key 应保留")
	}
}
