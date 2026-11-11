package engine

// v180_test.go — v0.18.0 回归: 计划限速。
//
//  1. 解析: 合法行/注释/坏行跳过/跨午夜。
//  2. 生效计算: 命中/未命中/跨午夜边界。
//  3. 集成: 计划接管限速后真实下载被节流; 清除计划回落全局限速。

import (
	"crypto/rand"
	"net/http/httptest"
	"testing"
	"time"
)

func TestV180_Parse(t *testing.T) {
	rules := parseSpeedSchedule("# 注释\n09:00-18:00 2\n\n22:00-08:00 0\n坏行\n18:00-19:00\n24:00-25:00 1\n")
	if len(rules) != 2 {
		t.Fatalf("应解析出 2 条合法规则 (注释/空行/缺速率/非法钟点跳过), got %d", len(rules))
	}
	if rules[0].startMin != 540 || rules[0].endMin != 1080 || rules[0].mbps != 2 {
		t.Fatalf("规则 1 不符: %+v", rules[0])
	}
	if !rules[1].crosses {
		t.Fatalf("22:00-08:00 应判定跨午夜: %+v", rules[1])
	}
	if len(parseSpeedSchedule("")) != 0 {
		t.Fatal("空文本应得空计划")
	}
}

func TestV180_Effective(t *testing.T) {
	rules := parseSpeedSchedule("09:00-18:00 2\n22:00-08:00 0")
	cases := []struct {
		h, m, want int
	}{
		{9, 0, 2}, {12, 30, 2}, {17, 59, 2}, // 日间规则
		{18, 0, 0}, {21, 59, 0}, // 间隙 = 不限
		{22, 0, 0}, {23, 59, 0}, // 夜间规则 (速率 0 = 不限)
		{0, 0, 0}, {7, 59, 0}, // 跨午夜段
		{8, 0, 0}, // 夜间规则结束, 间隙
	}
	for _, c := range cases {
		got := effectiveSpeedMBps(rules, time.Date(2026, 1, 1, c.h, c.m, 0, 0, time.Local))
		if got != c.want {
			t.Fatalf("%02d:%02d 生效 = %d, 期望 %d", c.h, c.m, got, c.want)
		}
	}
}

// TestV180_Integration: 计划限速接管 (规则覆盖当前时刻, 1MB/s) → 4MB
// 下载耗时 ≥2.5s (满桶突发 1MB 属设计行为, 与 TestV100 断言语义一致);
// 清除计划 → 全局限速 0 → 秒下。集成层验证换桶链路。
func TestV180_Integration(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 4<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	// 计划: 全天限 1MB/s (范围 00:00-24:00 当日不跨)
	if _, err := m.SetSpeedSchedule("00:00-23:59 1"); err != nil {
		t.Fatal(err)
	}
	if got := m.SpeedScheduleNow(); got != 1 {
		t.Fatalf("SpeedScheduleNow = %d, 期望 1", got)
	}
	start := time.Now()
	id, err := m.StartURL(srv.URL+"/f.bin", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	var st TaskView
	for time.Now().Before(deadline) {
		for _, s := range m.States() {
			if s.ID == id && s.Status == "done" {
				st = s
			}
		}
		if st.Status == "done" {
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	if st.Status != "done" {
		t.Fatal("30s 未完成")
	}
	if el := time.Since(start); el < 2500*time.Millisecond {
		t.Fatalf("计划限速 1MB/s 下 4MB 只用了 %v —— 限速没生效", el)
	}
	// 清除计划 → 生效值回落 (全局 0 = 不限); 令牌桶应被撤掉
	if _, err := m.SetSpeedSchedule(""); err != nil {
		t.Fatal(err)
	}
	if got := m.SpeedScheduleNow(); got != 0 {
		t.Fatalf("清除计划后生效应回落全局 0, got %d", got)
	}
	if m.cl.limiter.Load() != nil {
		t.Fatal("清除计划后令牌桶应被撤掉 (0 = 不限)")
	}
}
