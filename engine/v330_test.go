package engine

// v330_test.go — v0.33.0 回归: 第二轮低风险清尾。
//
//  1. speed_schedule 边缘: 零长度窗口 ("10:10-10:10") 不再判成跨午夜
//     全天生效; 浮点速率取整 ("2.5" 不再被 Sscanf 静默截成 2);
//     parseHHMM 严格分段解析 (尾巴垃圾/多冒号拒绝)。
//  2. ExtractURLs IPv6 方括号 host: http://[2001:db8::1]:8080/f 完整
//     保留 (旧版把 ] 当截断符, 断成 http://[2001:db8)。
//  3. ServerCards 并发化: 行为不变 (顺序 = loggedServers 顺序, 由
//     TestV140_ServerCards 覆盖; 并发正确性由 race 检测器全量覆盖)。

import (
	"testing"
	"time"
)

func TestV330_SpeedScheduleZeroLengthWindow(t *testing.T) {
	// 10:10-10:10: 旧版 end<=start → crosses → 全天生效 (与直觉相反)
	rules := parseSpeedSchedule("10:10-10:10 2")
	if len(rules) != 0 {
		t.Fatalf("零长度窗口应视为无效行跳过, got %+v", rules)
	}
	// 全天用 00:00-23:59 表达 (合法且明确)
	rules = parseSpeedSchedule("00:00-23:59 3")
	if len(rules) != 1 || rules[0].mbps != 3 {
		t.Fatalf("00:00-23:59 应为一条全天规则, got %+v", rules)
	}
	// 跨午夜语义保持: 22:00-08:00
	rules = parseSpeedSchedule("22:00-08:00 0")
	if len(rules) != 1 || !rules[0].crosses {
		t.Fatalf("22:00-08:00 应为跨午夜规则, got %+v", rules)
	}
	if got := effectiveSpeedMBps(rules, time.Date(2026, 1, 1, 23, 30, 0, 0, time.Local)); got != 0 {
		t.Fatalf("23:30 应命中夜间规则, got %d", got)
	}
	if got := effectiveSpeedMBps(rules, time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)); got != 0 {
		t.Fatalf("12:00 不应命中任何规则 (无命中=不限), got %d", got)
	}
}

func TestV330_SpeedScheduleFloatSpeed(t *testing.T) {
	// "2.5": 旧版 Sscanf 静默截成 2; 现在四舍五入到 3
	rules := parseSpeedSchedule("09:00-18:00 2.5")
	if len(rules) != 1 || rules[0].mbps != 3 {
		t.Fatalf("2.5 应取整为 3, got %+v", rules)
	}
	// 2.4 → 2
	rules = parseSpeedSchedule("09:00-18:00 2.4")
	if len(rules) != 1 || rules[0].mbps != 2 {
		t.Fatalf("2.4 应取整为 2, got %+v", rules)
	}
	// 纯非数字 → 整行跳过
	if rules := parseSpeedSchedule("09:00-18:00 abc"); len(rules) != 0 {
		t.Fatalf("非数字速率应跳过整行, got %+v", rules)
	}
}

func TestV330_ParseHHMMStrict(t *testing.T) {
	cases := []struct {
		in   string
		ok   bool
		want int
	}{
		{"09:00", true, 540},
		{"23:59", true, 1439},
		{"00:00", true, 0},
		{"10:10abc", false, 0}, // 旧版 Sscanf 静默接受前缀
		{"1:2:3", false, 0},    // 多冒号
		{"24:00", false, 0},
		{"12:60", false, 0},
		{"-1:30", false, 0},
		{"abc", false, 0},
		{"12", false, 0},
	}
	for _, c := range cases {
		got, ok := parseHHMM(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("parseHHMM(%q) = (%d,%v), 期望 (%d,%v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestV330_ExtractURLsIPv6Bracket(t *testing.T) {
	text := "看这个 http://[2001:db8::1]:8080/files/a.zip 拿去 http://example.com/b.bin"
	urls := ExtractURLs(text)
	if len(urls) != 2 {
		t.Fatalf("应提取 2 条, got %v", urls)
	}
	if urls[0] != "http://[2001:db8::1]:8080/files/a.zip" {
		t.Fatalf("IPv6 方括号 host 应完整保留, got %q (旧版断在 ] 上)", urls[0])
	}
	if urls[1] != "http://example.com/b.bin" {
		t.Fatalf("普通 URL 应不受影响, got %q", urls[1])
	}
	// 方括号 host 不带端口
	urls = ExtractURLs("http://[::1]/x.bin")
	if len(urls) != 1 || urls[0] != "http://[::1]/x.bin" {
		t.Fatalf("无端口 IPv6 host 应完整保留, got %v", urls)
	}
}
