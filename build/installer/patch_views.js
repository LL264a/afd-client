// patch_views.js — SettingsView/TaskView/manifestEntry 字段扩展
const fs = require('fs');
let s = fs.readFileSync('engine/engine.go', 'utf8');
let ok = true;

// manifestEntry.Queue
const m1 = 'StartAt      time.Time         `json:"start_at,omitempty"`      // 定时开始 (v0.20.0)';
if (!s.includes(m1)) { console.log('MISS m1'); ok = false; }
s = s.replace(m1, m1 + '\n\tQueue        string            `json:"queue,omitempty"`         // 所在队列 (v0.23.0, main 省略)');

// TaskView.Queue
const t1 = '\t// StartAt v0.20.0: 定时开始时刻 (scheduled 态; 空 = 无)\n\tStartAt string `json:"start_at,omitempty"`\n}';
if (!s.includes(t1)) { console.log('MISS t1'); ok = false; }
s = s.replace(t1, '\t// StartAt v0.20.0: 定时开始时刻 (scheduled 态; 空 = 无)\n\tStartAt string `json:"start_at,omitempty"`\n\t// Queue v0.23.0: 所在队列 (main 省略)\n\tQueue string `json:"queue,omitempty"`\n}');

// SettingsView 扩展
const sv = '\tConflictPolicy   string `json:"conflict_policy"`   // auto-rename | overwrite | ask\n}';
if (!s.includes(sv)) { console.log('MISS sv'); ok = false; }
s = s.replace(sv, '\tConflictPolicy   string `json:"conflict_policy"`   // auto-rename | overwrite | ask\n\tAutoRetryMax     int         `json:"auto_retry_max"` // 自动重试次数 (0=关, 默认3)\n\tAutoCategory     bool        `json:"auto_category"`  // 分类归档开关\n\tProxyURL         string      `json:"proxy_url"`      // 代理 (空=环境变量/direct/URL)\n\tQueues           []QueueConf `json:"queues"`         // 队列列表\n\tSiteAuths        []SiteAuth  `json:"site_auths"`     // 站点认证库\n}');

// save: e.Queue
const q1 = 'ChunkSize: t.chunkSize, StartAt: t.startAt,\n\t\t\t}\n\t\t\tt.mu.Unlock()';
if (!s.includes(q1)) { console.log('MISS q1'); ok = false; }
s = s.replace(q1, 'ChunkSize: t.chunkSize, StartAt: t.startAt,\n\t\t\tQueue:      t.queue,\n\t\t}\n\t\tt.mu.Unlock()');

// load: t.queue
const q2 = 't.startAt = e.StartAt // v0.20.0: 定时恢复';
if (!s.includes(q2)) { console.log('MISS q2'); ok = false; }
s = s.replace(q2, q2 + '\n\t\tt.queue = e.Queue // v0.23.0: 队列恢复');

// Settings 组装
const sv2 = '\t\tConflictPolicy:   m.conflictPolicyLocked(),\n\t}';
if (!s.includes(sv2)) { console.log('MISS sv2'); ok = false; }
s = s.replace(sv2, '\t\tConflictPolicy:   m.conflictPolicyLocked(),\n\t\tAutoRetryMax:     m.AutoRetryMax(),\n\t\tAutoCategory:     m.conf.AutoCategory,\n\t\tProxyURL:         m.conf.ProxyURL,\n\t\tQueues:           m.Queues(),\n\t\tSiteAuths:        m.SiteAuths(),\n\t}');

// TaskView 组装: Queue
const tv = 'RetryIn: t.retryInSec(),\n\t\t\tStartAt: startAtStr,';
if (!s.includes(tv)) { console.log('MISS tv'); ok = false; }
s = s.replace(tv, 'RetryIn: t.retryInSec(),\n\t\t\tStartAt: startAtStr,\n\t\t\tQueue:   t.queueName(),');

fs.writeFileSync('engine/engine.go', s);
console.log(ok ? 'OK' : 'PARTIAL');
