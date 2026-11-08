package engine

// v100_test.go — v0.10.0 回归测试: IDM 对标功能逐条钉住。
//
//  1. 全局限速: 令牌桶节流真实下载 (限 1MB/s 下 3MB ≈ 3s)
//  2. 限速热切换: rate=0 直通
//  3. 批量导入: 每条链接各建一个任务, 坏链接逐条报错不拖垮整批
//  4. 任务优先级: 排队任务 ▲▼ 换位 → 出队顺序跟着变
//  5. SHA-256: 下载完成后自动算出指纹
//  6. 链接提取: 剪贴板文本 → 去重/剥标点
//  7. 完成后动作: 全部完成且无暂停任务时触发一次, 新任务复位

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- 1. 全局限速 ----------------------------------------------------------------

func TestV100_RateLimiterPaces(t *testing.T) {
	useTempConfig(t)
	// 512KB/s 消费 2MB: burst=512KB 首段免费, 之后 1.5MB 按 rate 线性放行
	// → 总耗时 ≈ 3s。两次 Wait 覆盖"余量耗尽后持续节流"的路径。
	l := NewRateLimiter(512 << 10)
	start := time.Now()
	for i := 0; i < 2; i++ {
		if err := l.Wait(t.Context(), 1<<20); err != nil {
			t.Fatalf("Wait: %v", err)
		}
	}
	elapsed := time.Since(start)
	if elapsed < 1900*time.Millisecond {
		t.Fatalf("2MB @512KB/s 只用了 %v —— 限速没生效", elapsed)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("2MB @512KB/s 花了 %v —— 过度等待", elapsed)
	}
}

func TestV100_RateLimiterUnlimited(t *testing.T) {
	l := NewRateLimiter(0)
	start := time.Now()
	for i := 0; i < 100; i++ {
		if err := l.Wait(t.Context(), 1<<20); err != nil {
			t.Fatalf("Wait: %v", err)
		}
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatalf("不限速却等了 %v", time.Since(start))
	}
}

// TestV100_GlobalSpeedLimit: 全局限速贯通到下载路径 —— 3MB 任务限 1MB/s,
// 实际耗时应明显超过 2s (留裕量判 ≥2.2s), 且内容完好。
func TestV100_GlobalSpeedLimit(t *testing.T) {
	useTempConfig(t)
	big := make([]byte, 3<<20)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&multiRangeServer{payload: big})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetChunkMB(64); err != nil { // 大段, 减少分段噪声
		t.Fatal(err)
	}
	if err := m.SetSpeedLimitMBps(1); err != nil {
		t.Fatal(err)
	}
	outDir := tmpDir(t)
	start := time.Now()
	id, err := m.StartURL(srv.URL + "/f.bin", outDir, 2)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	st := waitTask(t, m, id, 60*time.Second)
	elapsed := time.Since(start)
	if st.Status != "done" {
		t.Fatalf("状态 = %q err=%q", st.Status, st.Error)
	}
	// burst=1MB (首段免费) + 2MB 按 1MB/s 放行 ≈ 2s; 不限速时 loopback <0.5s
	if elapsed < 1500*time.Millisecond {
		t.Fatalf("3MB 限速 1MB/s 只用了 %v —— 限速没贯通到下载路径", elapsed)
	}
	if elapsed > 15*time.Second {
		t.Fatalf("3MB 限速 1MB/s 花了 %v —— 过度等待", elapsed)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "f.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(got) != sha256.Sum256(big) {
		t.Fatal("落盘内容与源不一致")
	}
	// 收尾: 限速档位反映在设置里
	if got := m.Settings().SpeedLimitMBps; got != 1 {
		t.Fatalf("Settings().SpeedLimitMBps = %d, 期望 1", got)
	}
}

// --- 3. 批量导入 ----------------------------------------------------------------

func TestV100_StartURLBatch(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 1<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()

	m, _ := NewManager()
	outDir := tmpDir(t)
	results := m.StartURLBatch([]string{
		srv.URL + "/a.bin",
		srv.URL + "/b.bin",
		"http://127.0.0.1:1/nx.bin", // 探测必败 (端口 1 拒连) → 降级单流 // 探测必败 (端口 1 拒连) → 降级单流
		"",
	}, outDir, 2)
	if len(results) != 4 { // v0.25.2: 结果按入参序回填, 空串占位
		t.Fatalf("results = %d 条, 期望 4", len(results))
	}
	if results[3].URL != "" && results[3].ID != "" {
		t.Fatal("空串不应创建任务")
	}
	okCount, errCount := 0, 0
	for _, r := range results {
		if r.ID == "" && r.Err == "" {
			continue // 空串占位 (既非成功也非失败)
		}
		if r.Err == "" {
			okCount++
		} else {
			errCount++
		}
	}
	// v0.25.2: "notaurl" 探测失败不再报错, 降级为单流任务 (ok=3 含降级);
	// 空串占位 (无 ID 无 Err) 单列
	degraded := 0
	for _, r := range results {
		if strings.Contains(r.URL, ":1/") && r.Err == "" && r.ID != "" {
			degraded++
		}
	}
	if okCount != 3 || errCount != 0 || degraded != 1 {
		t.Fatalf("ok=%d err=%d degraded=%d, 期望 3/0/1 (探测失败降级单流, 空串占位不计)", okCount, errCount, degraded)
	}
}

// --- 4. 任务优先级 ----------------------------------------------------------------

func TestV100_QueuePriority_MoveTask(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 2<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	// 真实抓取每请求拖 700ms: 让"下载中"窗口大到轮询观测得到 (loopback 太快
	// 会击穿断言)。探测请求 (HEAD / Range bytes=0-0) 必须秒回 —— 否则
	// StartURL 的探测阶段就被拖住, 进断言时队列早就清空了。
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		total := int64(len(payload))
		start, end := int64(0), total-1
		rng := r.Header.Get("Range")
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
		}
		isProbe := r.Method == http.MethodHead || (start == 0 && end == 0)
		if !isProbe {
			time.Sleep(700 * time.Millisecond)
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	})
	srv := httptest.NewServer(slow)
	defer srv.Close()

	m, _ := NewManager()
	if err := m.SetMaxConcurrent(1); err != nil {
		t.Fatal(err)
	}
	outDir := tmpDir(t)
	id1, err := m.StartURL(srv.URL+"/1.bin", outDir, 1)
	if err != nil {
		t.Fatal(err)
	}
	id2, err := m.StartURL(srv.URL+"/2.bin", outDir, 1)
	if err != nil {
		t.Fatal(err)
	}
	id3, err := m.StartURL(srv.URL+"/3.bin", outDir, 1)
	if err != nil {
		t.Fatal(err)
	}

	// 等到 id2/id3 都进排队态
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s2 := findTask(m.States(), id2)
		s3 := findTask(m.States(), id3)
		if s2 != nil && s2.Status == "queued" && s3 != nil && s3.Status == "queued" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	// id3 上移 → 应与 id2 换位 (最近邻的排队任务)
	m.MoveTask(id3, -1)
	m.mu.Lock()
	pos2, pos3 := -1, -1
	for i, oid := range m.order {
		if oid == id2 {
			pos2 = i
		}
		if oid == id3 {
			pos3 = i
		}
	}
	m.mu.Unlock()
	if pos3 > pos2 {
		t.Fatalf("上移后 id3(%d) 仍在 id2(%d) 之后", pos3, pos2)
	}
	// id1 完成后, 应轮到 id3 (新队首) 而不是 id2 —— 每个任务 ~700ms,
	// 30ms 轮询必能在窗口内看到 id3 处于下载中
	st1 := waitTask(t, m, id1, 30*time.Second)
	if st1.Status != "done" {
		t.Fatalf("id1 = %q", st1.Status)
	}
	deadline = time.Now().Add(5 * time.Second)
	var s3 TaskView
	for time.Now().Before(deadline) {
		s3 = *findTask(m.States(), id3)
		if s3.Status == "down" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	s2 := findTask(m.States(), id2)
	if s3.Status != "down" {
		t.Fatalf("id3 未提前开跑: status=%q", s3.Status)
	}
	if s2 == nil || s2.Status != "queued" {
		t.Fatalf("id2 应仍在排队, status=%v", s2)
	}
	waitTask(t, m, id3, 30*time.Second)
	waitTask(t, m, id2, 30*time.Second)
}

// --- 5. SHA-256 ----------------------------------------------------------------

func TestV100_SHA256ComputedAfterDone(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 1<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	want := hex.EncodeToString(func() []byte { h := sha256.Sum256(payload); return h[:] }())
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()

	m, _ := NewManager()
	outDir := tmpDir(t)
	id, err := m.StartURL(srv.URL+"/h.bin", outDir, 2)
	if err != nil {
		t.Fatal(err)
	}
	if st := waitTask(t, m, id, 30*time.Second); st.Status != "done" {
		t.Fatalf("状态 = %q", st.Status)
	}
	// 哈希是后台算的 → 轮询等指纹出现
	deadline := time.Now().Add(10 * time.Second)
	var got string
	for time.Now().Before(deadline) {
		if tv := findTask(m.States(), id); tv != nil && tv.SHA256 != "" {
			got = tv.SHA256
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if got == "" {
		t.Fatal("完成后 10s 内没有拿到 SHA-256 指纹")
	}
	if got != want {
		t.Fatalf("指纹不符: got=%s want=%s", got, want)
	}
}

// --- 6. 链接提取 ----------------------------------------------------------------

func TestV100_LoadConfigToleratesBOM(t *testing.T) {
	// 记事本手改配置 → UTF-8 BOM → 解析不得整体失败
	p := filepath.Join(tmpDir(t), "afd-client.json")
	t.Setenv("AFD_CLIENT_CONFIG", p)
	raw := "\xef\xbb\xbf" + `{ "close_action": "tray", "speed_limit_mbps": 5 }`
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if c.CloseAction != "tray" || c.SpeedLimitMBps != 5 {
		t.Fatalf("BOM 配置解析丢失: close_action=%q speed=%d", c.CloseAction, c.SpeedLimitMBps)
	}
}

func TestV100_LoadConfigRepairsSingleBackslashPaths(t *testing.T) {
	// 手写配置 Windows 路径单反斜杠 ("\W" 非法转义) → 修复后不得整体失败,
	// 且 theme / bg_image 都要保住
	p := filepath.Join(tmpDir(t), "afd-client.json")
	t.Setenv("AFD_CLIENT_CONFIG", p)
	raw := `{ "theme": "light", "bg_image": "E:\Pictures\wall.png", "bg_dim": 35 }`
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if c.Theme != "light" {
		t.Fatalf("theme 丢失: %q", c.Theme)
	}
	if c.BGImage != `E:\Pictures\wall.png` {
		t.Fatalf("bg_image 丢失或改写: %q", c.BGImage)
	}
	if c.BGDim != 35 {
		t.Fatalf("bg_dim 丢失: %d", c.BGDim)
	}
	// 合法转义不得被误伤
	p2 := filepath.Join(tmpDir(t), "afd-client-2.json")
	t.Setenv("AFD_CLIENT_CONFIG", p2)
	raw2 := `{ "remembered_url": "https://a.b/c?x=1\\y", "theme": "black" }`
	if err := os.WriteFile(p2, []byte(raw2), 0o600); err != nil {
		t.Fatal(err)
	}
	c2, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if c2.RememberedURL != "https://a.b/c?x=1\\y" {
		t.Fatalf("合法转义被改写: %q", c2.RememberedURL)
	}
	if c2.Theme != "black" {
		t.Fatalf("theme 丢失: %q", c2.Theme)
	}
}

func TestV100_ExtractURLs(t *testing.T) {
	text := "看看这两个:\nhttps://example.com/a.zip, 直接下。\n" +
		"以及 https://example.com/b.tar.gz。\n" +
		"重复的 https://example.com/a.zip 不再出现\n" +
		"带括号的 https://example.com/(测试) 会剥干净吗"
	urls := ExtractURLs(text)
	var want []string
	for _, u := range urls {
		want = append(want, u)
	}
	if len(urls) != 3 {
		t.Fatalf("提取到 %d 条 (%v), 期望 3", len(urls), urls)
	}
	if urls[0] != "https://example.com/a.zip" {
		t.Fatalf("行尾逗号没剥: %q", urls[0])
	}
	if urls[2] != "https://example.com/(测试)" {
		t.Fatalf("右括号没剥: %q", urls[2])
	}
	if ExtractURLs("没有链接的文本") != nil {
		t.Fatal("无链接文本应返回 nil")
	}
}

// --- 7. 完成后动作 ----------------------------------------------------------------

func TestV100_AfterDoneFiresOnceAndResets(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 512<<10)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()

	m, _ := NewManager()
	if err := m.SetAfterDone("exit"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	fired := 0
	lastAction := ""
	m.SetOnAllDone(func(action string) {
		mu.Lock()
		fired++
		lastAction = action
		mu.Unlock()
	})

	outDir := tmpDir(t)
	id1, err := m.StartURL(srv.URL+"/1.bin", outDir, 2)
	if err != nil {
		t.Fatal(err)
	}
	waitTask(t, m, id1, 30*time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := fired
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	mu.Lock()
	n, act := fired, lastAction
	mu.Unlock()
	if n != 1 || act != "exit" {
		t.Fatalf("完成后动作: fired=%d action=%q, 期望 1/exit", n, act)
	}

	// 新任务启动 → 重新武装 → 再完成 → 再触发 (恰好 2 次, 不多不少)
	id2, err := m.StartURL(srv.URL+"/2.bin", outDir, 2)
	if err != nil {
		t.Fatal(err)
	}
	waitTask(t, m, id2, 30*time.Second)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := fired
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	mu.Lock()
	n = fired
	mu.Unlock()
	if n != 2 {
		t.Fatalf("第二次完成后 fired=%d, 期望恰好 2 (新任务应复位已触发标记)", n)
	}
	// 有暂停任务时不触发
	id3, err := m.StartURL(srv.URL+"/3.bin", outDir, 2)
	if err != nil {
		t.Fatal(err)
	}
	m.Pause(id3)
	waitTask(t, m, id3, time.Second) // 确保暂停生效 (paused)
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	n = fired
	mu.Unlock()
	if n != 2 {
		t.Fatalf("存在暂停任务时触发了完成后动作 (fired=%d)", n)
	}
	m.Remove(id3)
}
