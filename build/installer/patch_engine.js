// patch_engine.js — v0.23.0 引擎主体补丁 (队列/重试可配/站点库/分类/导入导出)
const fs = require('fs');
const ok = (label, cond) => { if (!cond) { console.log('MISS: ' + label); process.exit(1); } };

let s = fs.readFileSync('engine/engine.go', 'utf8');

// ---- ④ 多队列: acquireSlot/releaseSlot/pump 按队列 + 全局总闸 ----
ok('slot1', s.includes('func (m *Manager) acquireSlot(t *task) bool {'));
s = s.replace('func (m *Manager) acquireSlot(t *task) bool {',
  `// queueLimit: 队列并发上限 (0 = 不限)。main 队列沿用全局 MaxConcurrent 语义。
func (m *Manager) queueLimit(name string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.queueLimitLocked(name)
}

func (m *Manager) queueLimitLocked(name string) int {
	for _, q := range m.conf.Queues {
		if q.Name == name {
			return q.MaxConcurrent
		}
	}
	if name == "main" {
		return m.concurrencyLimitLocked() // 全局并发 = main 队列 (向后兼容)
	}
	return 0
}

// qActiveOf: 队列在跑任务数 (m.mu 必须已持有)。
func (m *Manager) qActiveOf(name string) int {
	if m.qActive == nil {
		return 0
	}
	return m.qActive[name]
}

func (m *Manager) acquireSlot(t *task) bool {`);

// acquireSlot 本体改造 (找现有实现的核心判定)
ok('slot2', s.includes('func (m *Manager) acquireSlot'));
{
  const re = /func \(m \*Manager\) acquireSlot\(t \*task\) bool \{[\s\S]*?\n\}\n/;
  const m1 = s.match(re);
  ok('slot-body', m1);
  const old = m1[0];
  const body = old;
  // 读取现有实现以理解结构后重写 (保留并发语义: 全局闸 + 队列闸)
  ok('slot-has-active', body.includes('m.active'));
  const neu = `func (m *Manager) acquireSlot(t *task) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t.slotHeld {
		return true
	}
	if m.active >= m.concurrencyLimitLocked() {
		return false // 全局总闸 (所有队列合计)
	}
	if n := m.queueLimitLocked(t.queueName()); n > 0 && m.qActiveOf(t.queueName()) >= n {
		return false // 该队列已满 (0 = 不限)
	}
	m.active++
	t.slotHeld = true
	if m.qActive == nil {
		m.qActive = map[string]int{}
	}
	m.qActive[t.queueName()]++
	return true
}
`;
  s = s.replace(old, neu);
}

ok('slot3', s.includes('func (m *Manager) releaseSlot(t *task) {'));
{
  const re = /func \(m \*Manager\) releaseSlot\(t \*task\) \{[\s\S]*?\n\}\n/;
  const m1 = s.match(re);
  ok('slot3-body', m1);
  const neu = `func (m *Manager) releaseSlot(t *task) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !t.slotHeld {
		return
	}
	t.slotHeld = false
	m.active--
	if m.qActive == nil {
		return
	}
	if m.qActive[t.queueName()] > 0 {
		m.qActive[t.queueName()]--
	}
}
`;
  s = s.replace(m1[0], neu);
}

// pump: pending 里取第一个"队列+全局都有位"的任务 (跳过队满的)
ok('pump', s.includes('func (m *Manager) pump() {'));
{
  const re = /func \(m \*Manager\) pump\(\) \{[\s\S]*?\n\}\n\n\/\/ removeID/;
  const m1 = s.match(re);
  ok('pump-body', m1);
  const neu = `func (m *Manager) pump() {
	for {
		m.mu.Lock()
		if len(m.pending) == 0 || m.active >= m.concurrencyLimitLocked() {
			m.mu.Unlock()
			return
		}
		pendingSet := make(map[string]bool, len(m.pending))
		for _, id := range m.pending {
			pendingSet[id] = true
		}
		// 按 order 顺序找第一个"全局与所在队列都有空位"的排队任务
		// (队满的跳过继续找 —— 不让一个满队列堵住其它队列的活)
		id := ""
		for _, oid := range m.order {
			if !pendingSet[oid] {
				continue
			}
			t := m.tasks[oid]
			if t == nil {
				id = oid
				break
			}
			lim := m.queueLimitLocked(t.queueName())
			if lim <= 0 || m.qActiveOf(t.queueName()) < lim {
				id = oid
				break
			}
		}
		if id == "" {
			id = m.pending[0] // 兜底 (全满则等 releaseSlot 再 pump)
		}
		m.pending = removeID(m.pending, id)
		t := m.tasks[id]
		if t == nil {
			m.mu.Unlock()
			continue
		}
		m.active++
		t.slotHeld = true
		if m.qActive == nil {
			m.qActive = map[string]int{}
		}
		m.qActive[t.queueName()]++
		m.mu.Unlock()

		t.mu.Lock()
		if t.removed {
			t.mu.Unlock()
			m.releaseSlot(t)
			continue
		}
		t.queued = false
		t.mu.Unlock()
		t.launch(m)
	}
}

// removeID`;
  s = s.replace(re, neu);
}

// ---- ⑤ 站点库 + ⑥ 分类: startMulti/createTask 应用点 ----
ok('site1', s.includes('for i := range sources {\n\t\tif sources[i].Kind == "url" {\n\t\t\tsources[i].Headers = headers\n\t\t}\n\t}'));
s = s.replace('for i := range sources {\n\t\tif sources[i].Kind == "url" {\n\t\t\tsources[i].Headers = headers\n\t\t}\n\t}',
  `for i := range sources {
		if sources[i].Kind != "url" {
			continue
		}
		// v0.23.0 站点认证库: 按 host 匹配自动带 (任务显式 headers 优先覆盖)
		merged := map[string]string{}
		for k, v := range m.siteAuthFor(sources[i].URL) {
			merged[k] = v
		}
		for k, v := range headers {
			merged[k] = v
		}
		if len(merged) > 0 {
			sources[i].Headers = merged
		}
	}`);

ok('cat1', s.includes('outDir = m.resolveOutDir(outDir)'));
s = s.replace('outDir = m.resolveOutDir(outDir)',
  `outDir = m.resolveOutDir(outDir)
	// v0.23.0 分类归档: 未显式指定目录 (空/默认下载根) 时按扩展名归类
	if outDir == "" || outDir == m.DownloadDir() {
		if sub := m.categoryFor(name); sub != "" {
			outDir = filepath.Join(outDir, sub)
		}
	}`);

fs.writeFileSync('engine/engine.go', s);
console.log('ENGINE PATCH 1 OK');
