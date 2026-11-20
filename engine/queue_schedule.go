package engine

// queue_schedule.go — v0.37.0: 队列级周期调度 (IDM Scheduler 的队列语义)。
//
// 每个队列可设一条 "启动/停止时刻" 规则 (QueueSchedule, 配置持久化):
//
//	窗口内  → 该队列的 paused 任务自动 requestStart (到点恢复全部)
//	窗口外  → 该队列 down/queued/probing 任务自动 Pause (退出窗口即停)
//
// Start/Stop 为 "HH:MM" (本地时区); Stop < Start = 跨午夜
// (22:00-06:00 = 22 点到次日 6 点)。Start == Stop 视为无效规则
// (想要全天用 00:00-23:59, 与计划限速 v0.33.0 的裁决一致)。
//
// 工程形态对标 speed_schedule.go: 纯函数判定 + Manager 30s 巡回;
// 巡回只在窗口态翻转时动作 (上次态与本次一致 = 不动作, 防巡回风暴),
// 上次窗口态记在内存 map (per 规则, m.mu 保护), 不落配置 —— 规则增改
// 时清缓存, 下轮按首次观察重新动作。
//
// 语义裁决 (有意简化, 对照报告 #3):
//   - 窗口翻转以队列为单位整体接管 —— 进窗口恢复该队列**全部** paused
//     任务 (含用户手动暂停的); 出窗口暂停该队列**全部**在跑/排队/探测
//     任务 (含用户手动继续的)。两次翻转之间用户随便手动操作, 下一次
//     翻转时队列整体回到规则语义 (IDM 计划任务的"时段接管"同款)。
//   - error 态任务两边都不碰 (自动重试归 retryLoop 管, 不抢它的活);
//     done/任务级定时 (scheduled) 也不碰 —— 任务定时是更具体的用户意图。
//
// 锁序铁律: 巡回只持 m.mu 做快照/登记, Pause/requestStart 一律锁外调
// (它们自取 m.mu/t.mu —— 持 m.mu 调 = 自死锁, 家规 #1)。

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// queueWindow: 解析后的队列窗口 (分钟数 0-1439, 本地时区)。
type queueWindow struct {
	startMin int
	stopMin  int
	crosses  bool // stop < start → 跨午夜
}

// parseQueueSchedule: 解析规则的起止时刻。非法输入 (空/格式错/越界/
// Start == Stop 零长度窗口) → ok=false, 调用方按"无有效窗口"处理。
func parseQueueSchedule(rule QueueSchedule) (queueWindow, bool) {
	start, ok1 := parseHHMM(strings.TrimSpace(rule.Start))
	stop, ok2 := parseHHMM(strings.TrimSpace(rule.Stop))
	if !ok1 || !ok2 || start == stop {
		return queueWindow{}, false
	}
	return queueWindow{startMin: start, stopMin: stop, crosses: stop < start}, true
}

// contains: 分钟数是否落在窗口内 (含跨午夜)。边界语义与计划限速一致:
// [start, stop) —— 到 stop 时刻即出窗。
func (w queueWindow) contains(cur int) bool {
	if w.crosses {
		return cur >= w.startMin || cur < w.stopMin
	}
	return cur >= w.startMin && cur < w.stopMin
}

// inQueueWindow: now 是否落在规则的窗口内 (含跨午夜)。
// 非法规则 → false (不在任何窗口; 巡回另有可解析预检, 不会误暂停)。
func inQueueWindow(rule QueueSchedule, now time.Time) bool {
	w, ok := parseQueueSchedule(rule)
	if !ok {
		return false
	}
	return w.contains(now.Hour()*60 + now.Minute())
}

// queueScheduleLoop: 队列调度巡回 —— 每 30s 对照各启用规则检查窗口态,
// 翻转时对整队列做恢复/暂停。窗口边界触发的即时性 = 巡回间隔 (≤30s),
// 与计划限速同级; 动作写任务日志 (t.logf) 可追溯。
func (m *Manager) queueScheduleLoop() {
	tk := time.NewTicker(30 * time.Second)
	defer tk.Stop()
	for range tk.C {
		m.applyQueueSchedules(time.Now())
	}
}

// applyQueueSchedules: 巡回主体 (now 可注入 —— 测试确定性)。
// 每个启用规则: 上次窗口态与本次一致 → 不动作 (防巡回风暴); 翻转或
// 首次观察 → 对该队列全体任务施加窗口态。非法规则惰性 (不动作)。
func (m *Manager) applyQueueSchedules(now time.Time) {
	type flip struct {
		rule QueueSchedule
		in   bool
	}
	var flips []flip
	m.mu.Lock()
	for _, r := range m.conf.QueueSchedules {
		if !r.Enabled {
			continue
		}
		if _, ok := parseQueueSchedule(r); !ok {
			continue // 起止时刻非法 → 惰性 (手编坏配置不触发误暂停)
		}
		in := inQueueWindow(r, now)
		if last, seen := m.qsLastIn[r.Name]; seen && last == in {
			continue // 窗口态没变, 别动 (巡回风暴防线)
		}
		if m.qsLastIn == nil {
			m.qsLastIn = map[string]bool{}
		}
		m.qsLastIn[r.Name] = in // 先登记再动手 (幂等; 下轮态一致自然不再触发)
		flips = append(flips, flip{rule: r, in: in})
	}
	m.mu.Unlock()
	for _, f := range flips {
		m.applyQueueWindow(f.rule, f.in)
	}
}

// applyQueueWindow: 把一个队列整体拉到窗口态。必须在锁外调用
// (Pause/requestStart 自取 m.mu —— 锁内调 = 自死锁)。
func (m *Manager) applyQueueWindow(rule QueueSchedule, inWindow bool) {
	m.mu.Lock()
	ids := append([]string(nil), m.order...)
	m.mu.Unlock()
	for _, id := range ids {
		t := m.task(id)
		if t == nil || t.queueName() != rule.Name {
			continue
		}
		switch t.status() {
		case "paused":
			if !inWindow {
				continue
			}
			t.logf("队列调度: 窗口 %s-%s 开始, 自动继续", rule.Start, rule.Stop)
			m.requestStart(t) // 锁外 (家规: 持锁禁调 requestStart)
		case "down", "queued", "probing":
			if inWindow {
				continue
			}
			t.logf("队列调度: 窗口 %s-%s 结束, 自动暂停", rule.Start, rule.Stop)
			m.Pause(id) // 锁外 (Pause 取消在途请求/断流, IDM 语义)
		}
		// done/error/scheduled 不碰 (见文件头语义裁决)
	}
}

// QueueSchedules: 队列调度规则视图 (调度面板)。
func (m *Manager) QueueSchedules() []QueueSchedule {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]QueueSchedule, len(m.conf.QueueSchedules))
	copy(out, m.conf.QueueSchedules)
	return out
}

// SetQueueSchedule: 设置一个队列的调度规则 (按 Name upsert)。
// name 必须是既有队列 (main 或 conf.Queues 之一); Start/Stop 须可解析
// 且不等 (零长度窗口无效)。保存后清上次窗口态缓存 → 下一次巡回 (≤30s)
// 按首次观察对新窗口态动作 (启用的规则当场生效, 不用等到下一个边界)。
func (m *Manager) SetQueueSchedule(rule QueueSchedule) error {
	rule.Name = strings.TrimSpace(rule.Name)
	rule.Start = strings.TrimSpace(rule.Start)
	rule.Stop = strings.TrimSpace(rule.Stop)
	if rule.Name == "" {
		return errors.New("队列名为空")
	}
	if _, ok := parseQueueSchedule(rule); !ok {
		return fmt.Errorf(`起止时刻无效 (格式 "HH:MM" 且不能相等; 想要全天用 00:00-23:59): %s-%s`, rule.Start, rule.Stop)
	}
	m.mu.Lock()
	ok := rule.Name == "main"
	for _, q := range m.conf.Queues {
		if q.Name == rule.Name {
			ok = true
			break
		}
	}
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("队列 %q 不存在", rule.Name)
	}
	replaced := false
	for i := range m.conf.QueueSchedules {
		if m.conf.QueueSchedules[i].Name == rule.Name {
			m.conf.QueueSchedules[i] = rule
			replaced = true
			break
		}
	}
	if !replaced {
		m.conf.QueueSchedules = append(m.conf.QueueSchedules, rule)
	}
	delete(m.qsLastIn, rule.Name) // 规则变了, 上次窗口态作废 (下轮按首次观察动作)
	m.mu.Unlock()
	return m.conf.save()
}

// RemoveQueueSchedule: 删除一个队列的调度规则 (该队列恢复手动管理)。
func (m *Manager) RemoveQueueSchedule(name string) error {
	m.mu.Lock()
	removed := false
	for i := range m.conf.QueueSchedules {
		if m.conf.QueueSchedules[i].Name == name {
			m.conf.QueueSchedules = append(m.conf.QueueSchedules[:i], m.conf.QueueSchedules[i+1:]...)
			removed = true
			break
		}
	}
	delete(m.qsLastIn, name)
	m.mu.Unlock()
	if !removed {
		return errors.New("该队列没有调度规则")
	}
	return m.conf.save()
}
