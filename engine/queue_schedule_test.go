package engine

// queue_schedule_test.go — v0.37.0 队列级周期调度回归。
//
//  1. inQueueWindow/parseQueueSchedule 纯函数: 普通窗口 / 跨午夜 / 边界 /
//     非法输入 (空/越界/垃圾尾巴/零长度窗口)
//  2. SetQueueSchedule / RemoveQueueSchedule 校验: main 允许 / 未知队列
//     拒绝 / 同名 upsert / 配置跨实例持久化 / 重复删除报错
//  3. 集成: httptest 任务 + 规则 → 强制触发巡回 (applyQueueSchedules
//     注入 now, 测试确定性) → 断言 paused/down 翻转 + 跨午夜双向翻转 +
//     队列隔离 (night 规则不波及 main) + 防巡回风暴 (同态二巡不动作) +
//     禁用规则惰性

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// qsAt: 构造本地时区 "今天 h:m" 的时刻 (inQueueWindow 只看钟点, 日期无所谓)。
func qsAt(h, m int) time.Time {
	return time.Date(2026, 11, 20, h, m, 0, 0, time.Local)
}

// TestQueueSched_InWindow: 纯函数 — 普通窗口 [09:00,18:00) 与跨午夜
// [22:00, 次日 06:00), 边界含起点不含终点 (与计划限速同一裁决)。
func TestQueueSched_InWindow(t *testing.T) {
	plain := QueueSchedule{Name: "main", Start: "09:00", Stop: "18:00", Enabled: true}
	w, ok := parseQueueSchedule(plain)
	if !ok || w.startMin != 540 || w.stopMin != 1080 || w.crosses {
		t.Fatalf("普通窗口解析: %+v ok=%v", w, ok)
	}
	for _, c := range []struct{ h, m int }{{9, 0}, {12, 0}, {17, 59}} {
		if !inQueueWindow(plain, qsAt(c.h, c.m)) {
			t.Fatalf("%02d:%02d 应在普通窗口内", c.h, c.m)
		}
	}
	for _, c := range []struct{ h, m int }{{8, 59}, {18, 0}, {23, 0}} {
		if inQueueWindow(plain, qsAt(c.h, c.m)) {
			t.Fatalf("%02d:%02d 应在普通窗口外 (左闭右开, 到点即出窗)", c.h, c.m)
		}
	}

	cross := QueueSchedule{Name: "night", Start: "22:00", Stop: "06:00", Enabled: true}
	w, ok = parseQueueSchedule(cross)
	if !ok || !w.crosses {
		t.Fatalf("跨午夜窗口解析 (Stop<Start → crosses): %+v ok=%v", w, ok)
	}
	for _, c := range []struct{ h, m int }{{22, 0}, {23, 59}, {0, 0}, {3, 30}, {5, 59}} {
		if !inQueueWindow(cross, qsAt(c.h, c.m)) {
			t.Fatalf("%02d:%02d 应在跨午夜窗口内", c.h, c.m)
		}
	}
	for _, c := range []struct{ h, m int }{{6, 0}, {12, 0}, {21, 59}} {
		if inQueueWindow(cross, qsAt(c.h, c.m)) {
			t.Fatalf("%02d:%02d 应在跨午夜窗口外", c.h, c.m)
		}
	}
}

// TestQueueSched_InvalidRules: 非法输入 → 解析失败且不在任何窗口
// (巡回侧对非法规则惰性, 不会误判成"全天窗外"而误暂停)。
func TestQueueSched_InvalidRules(t *testing.T) {
	for _, bad := range []QueueSchedule{
		{Name: "x", Start: "", Stop: "06:00"},       // 起点空
		{Name: "x", Start: "22:00", Stop: ""},       // 终点空
		{Name: "x", Start: "25:00", Stop: "06:00"},  // 小时越界
		{Name: "x", Start: "22:00", Stop: "06:60"},  // 分钟越界
		{Name: "x", Start: "abc", Stop: "06:00"},    // 非数字
		{Name: "x", Start: "1:2:3", Stop: "06:00"},  // 多段
		{Name: "x", Start: "22:00x", Stop: "06:00"}, // 尾巴垃圾 (v0.33.0 同款严查)
		{Name: "x", Start: "10:10", Stop: "10:10"},  // 零长度窗口 (想要全天用 00:00-23:59)
	} {
		if _, ok := parseQueueSchedule(bad); ok {
			t.Fatalf("规则 %+v 应解析失败", bad)
		}
		if inQueueWindow(bad, qsAt(23, 0)) {
			t.Fatalf("规则 %+v 非法 → 不应在任何窗口", bad)
		}
	}
	// 前后空白容忍 (trim 后合法)
	if _, ok := parseQueueSchedule(QueueSchedule{Name: "x", Start: " 22:00 ", Stop: " 06:00 "}); !ok {
		t.Fatal("带空白的合法时刻应可解析 (trim)")
	}
}

// TestQueueSched_SetRemoveValidation: Set/Remove 校验 + upsert + 持久化。
func TestQueueSched_SetRemoveValidation(t *testing.T) {
	useTempConfig(t)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	// main 允许 (内置队列), 未知队列拒绝
	if err := m.SetQueueSchedule(QueueSchedule{Name: "main", Start: "09:00", Stop: "18:00", Enabled: true}); err != nil {
		t.Fatalf("main 队列规则应可设: %v", err)
	}
	if err := m.SetQueueSchedule(QueueSchedule{Name: "ghost", Start: "09:00", Stop: "18:00", Enabled: true}); err == nil {
		t.Fatal("未知队列的规则应被拒绝")
	}
	if err := m.SetQueueSchedule(QueueSchedule{Name: "main", Start: "10:10", Stop: "10:10", Enabled: true}); err == nil {
		t.Fatal("零长度窗口应被拒绝")
	}
	if err := m.SetQueueSchedule(QueueSchedule{Name: "", Start: "09:00", Stop: "18:00", Enabled: true}); err == nil {
		t.Fatal("空队列名应被拒绝")
	}
	// 同名 upsert: 覆盖不追加
	if err := m.SetQueueSchedule(QueueSchedule{Name: "main", Start: "22:00", Stop: "06:00", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	rs := m.QueueSchedules()
	if len(rs) != 1 || rs[0].Start != "22:00" || rs[0].Stop != "06:00" || rs[0].Name != "main" {
		t.Fatalf("同名规则应覆盖: %+v", rs)
	}
	// 持久化: 新实例从配置读回
	m2, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if rs = m2.QueueSchedules(); len(rs) != 1 || rs[0].Name != "main" || !rs[0].Enabled {
		t.Fatalf("规则应跨实例持久化: %+v", rs)
	}
	if err := m2.RemoveQueueSchedule("main"); err != nil {
		t.Fatalf("已存规则应可删: %v", err)
	}
	if err := m2.RemoveQueueSchedule("main"); err == nil {
		t.Fatal("重复删除应报错")
	}
	if len(m2.QueueSchedules()) != 0 {
		t.Fatal("删除后规则应为空")
	}
}

// TestQueueSched_ApplyFlipsQueue: 集成 — 任务 + 规则 → 注入 now 强制触发
// 巡回 → 断言整队列 paused/down 翻转、跨午夜双向、队列隔离、防风暴、禁用惰性。
func TestQueueSched_ApplyFlipsQueue(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	restore := speedup()
	defer restore()

	// 128MB / 8MB 段 = 16 段 × ≥80ms → 断言窗口内任务必然还在跑
	payload := bytes.Repeat([]byte{0x5A}, 128<<20)
	srv := httptest.NewServer(&slowRangeServer{payload: payload, delay: 80 * time.Millisecond})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	_ = m.SetDownloadDir(tmpDir(t))
	if err := m.AddQueue("night", 0); err != nil {
		t.Fatal(err)
	}

	// night 队列任务: 创建即暂停 (探测收尾见 paused 不启动)
	idN, err := m.StartURL(srv.URL+"/night.bin", "", 1)
	if err != nil {
		t.Fatalf("StartURL night: %v", err)
	}
	if err := m.SetTaskQueue(idN, "night"); err != nil {
		t.Fatalf("SetTaskQueue: %v", err)
	}
	m.Pause(idN)
	waitStatus(t, m, idN, "paused")

	// main 队列任务: 跑起来 (对照 — 不该被 night 规则波及)
	idM, err := m.StartURL(srv.URL+"/main.bin", "", 1)
	if err != nil {
		t.Fatalf("StartURL main: %v", err)
	}
	waitStatus(t, m, idM, "down")

	// 全天窗口 (00:00-23:59) + 注入 12:00 → night 的 paused 任务自动继续
	if err := m.SetQueueSchedule(QueueSchedule{Name: "night", Start: "00:00", Stop: "23:59", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	m.applyQueueSchedules(qsAt(12, 0))
	waitStatus(t, m, idN, "down")
	if tv := findTask(m.States(), idM); tv != nil && tv.Status == "paused" {
		t.Fatalf("night 规则不该波及 main 队列任务: %+v", tv)
	}

	// 改成 00:00-01:00 (12:00 在窗外) → 巡回翻转 → night 任务自动暂停
	if err := m.SetQueueSchedule(QueueSchedule{Name: "night", Start: "00:00", Stop: "01:00", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	m.applyQueueSchedules(qsAt(12, 0))
	waitStatus(t, m, idN, "paused")
	if tv := findTask(m.States(), idM); tv != nil && tv.Status == "paused" {
		t.Fatalf("出窗暂停不该波及 main 队列任务: %+v", tv)
	}

	// 防巡回风暴: 上次窗口态与本次一致 → 二巡不动作 (日志行数不变)
	tk := m.task(idN)
	if tk == nil {
		t.Fatal("任务应在列表")
	}
	countQSLogs := func() int { return strings.Count(strings.Join(tk.Logs(), "\n"), "队列调度") }
	before := countQSLogs()
	m.applyQueueSchedules(qsAt(12, 0))
	if after := countQSLogs(); after != before {
		t.Fatalf("同态二巡不应动作: 队列调度日志 %d → %d", before, after)
	}

	// 跨午夜窗口 (22:00-06:00): 23:30 在窗内 → 暂停任务自动继续
	if err := m.SetQueueSchedule(QueueSchedule{Name: "night", Start: "22:00", Stop: "06:00", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	m.applyQueueSchedules(qsAt(23, 30))
	waitStatus(t, m, idN, "down")
	// 跨午夜出窗: 12:00 在窗外 → 再暂停
	m.applyQueueSchedules(qsAt(12, 0))
	waitStatus(t, m, idN, "paused")

	// 禁用规则 → 巡回整体惰性 (不触发任何动作)
	if err := m.SetQueueSchedule(QueueSchedule{Name: "night", Start: "00:00", Stop: "23:59", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	before = countQSLogs()
	m.applyQueueSchedules(qsAt(12, 0))
	if after := countQSLogs(); after != before {
		t.Fatalf("禁用规则不应触发动作: %d → %d", before, after)
	}
	if tv := findTask(m.States(), idN); tv == nil || tv.Status != "paused" {
		t.Fatalf("禁用规则下任务应保持暂停: %+v", tv)
	}
}
