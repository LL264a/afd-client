package engine

// v304_test.go — v0.30.4 补齐近期修复的回归测试 (此前只修代码没钉用例):
//   P0 重试退避表越界钳制 / update 版本数值比较 / HLS live 直播流检测 /
//   resolveConflict 重名候选耗尽报错 / config.save 序列化进锁。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestV304_RetryBackoffClamp: SetAutoRetryMax(20) + retryN 超出退避表 →
// 钳制到最后一档, 不再 index out of range 全进程崩溃 (P0)。
func TestV304_RetryBackoffClamp(t *testing.T) {
	useTempConfig(t)
	m, _ := NewManager()
	_ = m.SetAutoRetryMax(20) // 设置页允许到 20, 表只有 3 档
	tk := m.newTask("mx01", "clamp.bin", "clamp.bin", filepath.Join(tmpDir(t), "clamp.bin"), 2, nil, 0, nil)
	tk.mu.Lock()
	tk.errStr = "x"  // 失败态
	tk.retryN = 5    // 在 maxN(20) 之内、超出表长(3) —— 旧代码此处 panic
	tk.retryAt = time.Time{}
	tk.mu.Unlock()
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("scheduleAutoRetry 越界 panic (v0.30.3 修复回归): %v", r)
			}
		}()
		tk.scheduleAutoRetry(20)
	}()
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if tk.retryAt.IsZero() {
		t.Fatal("钳制后应仍排程重试 (停在最后一档)")
	}
	if tk.retryN != 6 {
		t.Fatalf("重试计数应递增: %d", tk.retryN)
	}
}

// TestV304_VersionLess: update 版本数值比较 (v0.30.3 修复: 旧版纯字符串
// 不等, release 回滚也报"发现新版")。
func TestV304_VersionLess(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"v0.30.3", "v0.29.8", false}, // 回滚 → 不是更新
		{"v0.29.9", "v0.29.10", true}, // 逐段数值比较 (字符串比较会判错)
		{"v0.30.2", "v0.30.2", false}, // 相等
		{"v0.29.8", "v0.30.0", true},
	}
	for _, c := range cases {
		if got := versionLess(c.a, c.b); got != c.want {
			t.Errorf("versionLess(%q, %q) = %v, 期望 %v", c.a, c.b, got, c.want)
		}
	}
}

// TestV304_HLSEndlist: live 直播流 (无 #EXT-X-ENDLIST) → 报错拒绝,
// 不再静默当 VOD 下成几秒的截断文件还标"已完成"。
func TestV304_HLSEndlist(t *testing.T) {
	live := "#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXTINF:10,\nseg1.ts\n#EXTINF:10,\nseg2.ts\n"
	_, err := parseHLS(live, "http://x/")
	if err == nil {
		t.Fatal("live 流 (无 ENDLIST) 应报错拒绝")
	}
	if !strings.Contains(err.Error(), "直播流") {
		t.Fatalf("错误信息应说明直播流原因: %v", err)
	}
	vod := live + "#EXT-X-ENDLIST\n"
	if _, err := parseHLS(vod, "http://x/"); err != nil {
		t.Fatalf("VOD (含 ENDLIST) 应正常解析: %v", err)
	}
}

// TestV304_ResolveConflictExhausted: 999 个重名候选全占用 → 返回空路径
// (调用方报错), 不再回落原名覆盖既有文件 (v0.30.3 修复的回归守卫)。
func TestV304_ResolveConflictExhausted(t *testing.T) {
	useTempConfig(t)
	m, _ := NewManager()
	dir := tmpDir(t)
	base := filepath.Join(dir, "c.bin")
	if err := os.WriteFile(base, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for n := 1; n < 1000; n++ {
		cand := filepath.Join(dir, "c ("+v304itoa(n)+").bin")
		if err := os.WriteFile(cand, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	outPath, _ := m.resolveConflict(base, "c.bin", "auto-rename")
	if outPath != "" {
		t.Fatalf("候选耗尽应返回空路径 (调用方报错), got %q", outPath)
	}
	b, err := os.ReadFile(base)
	if err != nil || string(b) != "x" {
		t.Fatalf("候选耗尽时原文件不应被覆盖: %v", err)
	}
}

func v304itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// TestV304_ConfigSaveLock: 序列化在 c.mu 内 —— 旧版锁外 marshal, 并发
// setter 后落盘覆盖先落盘 (丢更新)。验证: save 全程持锁。
func TestV304_ConfigSaveLock(t *testing.T) {
	useTempConfig(t)
	c, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		c.mu.Lock()
		time.Sleep(150 * time.Millisecond)
		c.mu.Unlock()
	}()
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	_ = c.save()
	if time.Since(start) < 100*time.Millisecond {
		t.Fatal("save 未全程持有 c.mu (序列化仍在锁外, 并发 setter 会丢更新)")
	}
}
