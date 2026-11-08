// patch_v25_engine.js — v0.25.0 引擎补丁: 任务日志 + 站点抓取 + ZIP 预览
// 正则行用拆分拼接避开转义地狱
const fs = require('fs');
const BQ = '`';
const ok = (l, c) => { if (!c) { console.log('MISS: ' + l); process.exit(1); } };

// ---- ① task 日志字段 ----
let t = fs.readFileSync('engine/task.go', 'utf8');
ok('t1', t.includes('// queue v0.23.0 (t.mu 保护): 任务所在队列 (main = 默认主队列)。'));
t = t.replace('// queue v0.23.0 (t.mu 保护): 任务所在队列 (main = 默认主队列)。',
  [
    '// logLines v0.25.0 (logMu 保护): 任务事件日志环形缓冲 (200 条) —',
    '// 开始/暂停/失败/重试/源降级/完成全时间线, 详情页「日志」页签展示。',
    '\tlogMu    sync.Mutex',
    '\tlogLines []string',
    '',
  ].join('\n') + '// queue v0.23.0 (t.mu 保护): 任务所在队列 (main = 默认主队列)。');

t += '\n// ---- 任务事件日志 (v0.25.0) ----\n' + [
  '',
  '// logf: 追加一条时间线日志 (环形 200 条)。',
  'func (t *task) logf(format string, args ...interface{}) {',
  '\tt.logMu.Lock()',
  '\tt.logLines = append(t.logLines, time.Now().Format("15:04:05")+" "+fmt.Sprintf(format, args...))',
  '\tif len(t.logLines) > 200 {',
  '\t\tt.logLines = t.logLines[len(t.logLines)-200:]',
  '\t}',
  '\tt.logMu.Unlock()',
  '}',
  '',
  '// Logs: 日志快照。',
  'func (t *task) Logs() []string {',
  '\tt.logMu.Lock()',
  '\tdefer t.logMu.Unlock()',
  '\tout := make([]string, len(t.logLines))',
  '\tcopy(out, t.logLines)',
  '\treturn out',
  '}',
  '',
  '// DoneBytes: 已完成字节 (Pause 日志展示用)。',
  'func (t *task) DoneBytes() int64 { return t.doneBytes.Load() }',
].join('\n');
fs.writeFileSync('engine/task.go', t);

// ---- 日志记录点 (engine.go) ----
let e = fs.readFileSync('engine/engine.go', 'utf8');
ok('e-launch', e.includes('t.startedAt = time.Now() // 首次开始 (继续/恢复不重置)'));
e = e.replace('t.startedAt = time.Now() // 首次开始 (继续/恢复不重置)',
  't.startedAt = time.Now() // 首次开始 (继续/恢复不重置)\n\t\tt.logf("开始下载 (%d 连接, %d 源)", conns, len(t.sources))');
ok('e-pause', e.includes('进程这时退出会丢最后一两个段的进度 (幂等可重下, 但没必要)。'));
e = e.replace('进程这时退出会丢最后一两个段的进度 (幂等可重下, 但没必要)。\n\tt.saveState()',
  '进程这时退出会丢最后一两个段的进度 (幂等可重下, 但没必要)。\n\tt.saveState()\n\tt.logf("已暂停 (已下载 %s)", humanBytes(t.DoneBytes()))');
ok('e-resume', e.includes('手动继续 = 立即开始 (用户显式 > 定时)'));
e = e.replace('t.startAt = time.Time{} // v0.20.0: 手动继续 = 立即开始 (用户显式 > 定时)\n\tt.mu.Unlock()\n\tm.requestStart(t)',
  't.startAt = time.Time{} // v0.20.0: 手动继续 = 立即开始 (用户显式 > 定时)\n\tt.mu.Unlock()\n\tt.logf("手动继续")\n\tm.requestStart(t)');

// ---- 失败/源停用 记录点 (task.go) ----
t = fs.readFileSync('engine/task.go', 'utf8');
ok('t-fail', t.includes('t.scheduleAutoRetry(m.AutoRetryMax()) // v0.17.0: 排程自动重试'));
t = t.replace('scheduleAutoRetry(maxN) // v0.17.0: 排程自动重试 (退避见 autoRetryBackoff)',
  't.logf("分段重试耗尽: %v", errText(lastErr))\n\t\t\tscheduleAutoRetry(maxN) // v0.17.0: 排程自动重试 (退避见 autoRetryBackoff)');
ok('t-srcdown', t.includes('ss.down.Store(true) // 该源连续失败超限 → 停用'));
t = t.replace('ss.down.Store(true) // 该源连续失败超限 → 停用',
  'ss.down.Store(true) // 该源连续失败超限 → 停用\n\t\t\t\t\tt.logf("源 %s 连续失败停用", sourceHost(ss.src))');
fs.writeFileSync('engine/task.go', t);

// ---- States 组装 + TaskView.Logs ----
e = fs.readFileSync('engine/engine.go', 'utf8');
ok('e-tv', e.includes('Queue:   t.queueName(),'));
e = e.replace('RetryIn: t.retryInSec(),\n\t\t\tStartAt: startAtStr,',
  'RetryIn: t.retryInSec(),\n\t\t\tStartAt: startAtStr,\n\t\t\tLogs:    t.Logs(),');
ok('e-tvfield', e.includes('// Queue v0.23.0: 所在队列 (main 省略)\n\tQueue string `json:"queue,omitempty"`\n}'));
e = e.replace('// Queue v0.23.0: 所在队列 (main 省略)\n\tQueue string `json:"queue,omitempty"`\n}',
  '// Queue v0.23.0: 所在队列 (main 省略)\n\tQueue string   `json:"queue,omitempty"`\n\t// Logs v0.25.0: 任务事件时间线 (详情页日志页签)\n\tLogs []string `json:"logs,omitempty"`\n}');
fs.writeFileSync('engine/engine.go', e);

// ---- ② scrapePageLinks (http.go) ----
let h = fs.readFileSync('engine/http.go', 'utf8');
if (!h.includes('func (c *Client) scrapePageLinks')) {
  const reLine = 're := regexp.MustCompile("(?i)(?:href|src)' + '\\\\s*=\\\\s*["\']([^"\'#]+)["\']")';
  h += '\n// ---- v0.25.0 站点抓取 ----\n' + [
    '',
    '// scrapePageLinks: 抓网页 HTML, 提取全部 href/src 链接 (绝对化+去重)。',
    'func (c *Client) scrapePageLinks(pageURL string) ([]string, error) {',
    '\tbody, _, err := c.fetchText(pageURL)',
    '\tif err != nil {',
    '\t\treturn nil, err',
    '\t}',
    '\t' + reLine,
    '\tseen := map[string]bool{}',
    '\tvar out []string',
    '\tfor _, m := range re.FindAllStringSubmatch(body, -1) {',
    '\t\tu := absURL(pageURL, strings.TrimSpace(m[1]))',
    '\t\tif u == "" || seen[u] {',
    '\t\t\tcontinue',
    '\t\t}',
    '\t\tseen[u] = true',
    '\t\tout = append(out, u)',
    '\t}',
    '\treturn out, nil',
    '}',
  ].join('\n');
  if (!h.includes('"regexp"')) h = h.replace('"net/http"', '"net/http"\n\t"regexp"');
  fs.writeFileSync('engine/http.go', h);
}

// ---- ScrapePage / ZipPreview (engine.go) ----
e = fs.readFileSync('engine/engine.go', 'utf8');
if (!e.includes('func (m *Manager) ScrapePage')) {
  e += '\n// ---- v0.25.0 站点抓取 / ZIP 预览 ----\n' + [
    '',
    '// ScrapePage v0.25.0: 站点抓取 —— 抓网页并提取全部链接 (批量导入用)。',
    'func (m *Manager) ScrapePage(pageURL string) ([]string, error) {',
    '\treturn m.cl.scrapePageLinks(strings.TrimSpace(pageURL))',
    '}',
    '',
    '// ZipEntry v0.25.0: zip 条目预览。',
    'type ZipEntry struct {',
    '\tName string `json:"name"`',
    '\tSize int64  `json:"size"`',
    '}',
    '',
    '// ZipPreview v0.25.0: 已完成 zip 任务的条目预览 (archive/zip 读中央目录)。',
    'func (m *Manager) ZipPreview(path string) ([]ZipEntry, error) {',
    '\tif !strings.EqualFold(filepath.Ext(path), ".zip") {',
    '\t\treturn nil, errors.New("不是 zip 文件")',
    '\t}',
    '\tzr, err := zip.OpenReader(path)',
    '\tif err != nil {',
    '\t\treturn nil, err',
    '\t}',
    '\tdefer zr.Close()',
    '\tout := make([]ZipEntry, 0, len(zr.File))',
    '\tfor _, f := range zr.File {',
    '\t\tif f.FileInfo().IsDir() {',
    '\t\t\tcontinue',
    '\t\t}',
    '\t\tout = append(out, ZipEntry{Name: f.Name, Size: int64(f.UncompressedSize64)})',
    '\t}',
    '\treturn out, nil',
    '}',
  ].join('\n');
  if (!e.includes('"archive/zip"')) e = e.replace('import (\n', 'import (\n\t"archive/zip"\n');
  fs.writeFileSync('engine/engine.go', e);
}
console.log('ENGINE V25 OK');
