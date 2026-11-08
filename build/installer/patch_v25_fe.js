// patch_v25_fe.js — v0.25.0 前端补丁 (日志页签/抓取/ZIP 预览)
// 全部替换用简单锚, 复杂模板用 join 构造, 避免嵌套转义
const fs = require('fs');
const ok = (l, c) => { if (!c) { console.log('MISS: ' + l); process.exit(1); } };

// ============ index.html ============
let h = fs.readFileSync('frontend/dist/index.html', 'utf8');

// ① 详情页「日志」tab
ok('h-dtab', h.includes('<button class="dtab" data-dt="links"'));
h = h.replace('<button class="dtab" data-dt="links" role="tab" aria-selected="false" type="button">链接</button>',
  '<button class="dtab" data-dt="links" role="tab" aria-selected="false" type="button">链接</button>\n          <button class="dtab" data-dt="logs" role="tab" aria-selected="false" type="button">日志</button>');
ok('h-dtlinks', h.includes('<div id="dt-links" hidden></div>'));
h = h.replace('<div id="dt-links" hidden></div>',
  '<div id="dt-links" hidden></div>\n        <div id="dt-logs" hidden></div>');

// ② 批量导入抓取入口
ok('h-newdlg', h.includes('id="batch-title"'));
const dlgHead = '<div class="dhead"><svg class="ic"><use href="#i-batch"/></svg><span id="batch-title">批量导入下载</span></div>';
const scrapeZone = [
  dlgHead,
  '      <div class="dbody" id="batch-scrape-zone" hidden>',
  '        <div class="flabel"><span>网页地址 — 抓取页面里的全部链接</span></div>',
  '        <div style="display:flex;gap:8px">',
  '          <input class="tinput" id="scrape-url" style="flex:1;height:32px" placeholder="https://example.com/downloads.html">',
  '          <button class="btn" id="btn-scrape" style="padding:2px 10px;font-size:11px">抓取</button>',
  '        </div>',
  '        <div id="scrape-status" style="font-size:11px;color:var(--muted);margin-top:6px"></div>',
  '        <div style="margin-top:10px;text-align:center"><button class="btn" id="btn-scrape-back" style="font-size:11px">← 返回粘贴模式</button></div>',
  '      </div>',
].join('\n');
h = h.replace(dlgHead, scrapeZone);

// ③ ZIP 预览对话框
ok('h-confirm', h.includes('<div class="overlay" id="confirm-dlg" hidden>'));
h = h.replace('<div class="overlay" id="confirm-dlg" hidden>',
  [
    '  <div class="overlay" id="zip-dlg" hidden>',
    '    <div class="dialog">',
    '      <div class="dhead"><svg class="ic"><use href="#i-folder"/></svg><span id="zip-dlg-title">ZIP 内容</span></div>',
    '      <div class="dbody"><div id="zip-dlg-body" style="max-height:300px;overflow-y:auto;border:1px solid var(--border);border-radius:var(--r-md);padding:4px"></div></div>',
    '      <div class="dfoot"><button class="btn primary" id="zip-dlg-close" type="button">关闭</button></div>',
    '    </div>',
    '  </div>',
    '',
  ].join('\n') + '  <div class="overlay" id="confirm-dlg" hidden>');
fs.writeFileSync('frontend/dist/index.html', h);

// ============ app.js ============
let s = fs.readFileSync('frontend/dist/app.js', 'utf8');

// ④ 日志页签渲染 (links 渲染块后)
ok('js-logstail', s.includes('$("#dt-links").hidden = curTab !== "links";\n}'));
s = s.replace('$("#dt-links").hidden = curTab !== "links";\n}',
  ['  if (curTab === "logs") {',
   '    // 日志页签: 任务事件时间线 (v0.25.0)',
   '    const logs = d.logs || [];',
   '    $("#dt-logs").innerHTML = `<div class="card" style="padding:10px var(--sp-3);font-family:Consolas,monospace;font-size:11.5px;line-height:1.8">' + '${logs.length ? logs.map(l => `<div style="direction:ltr">${esc(l)}</div>`).join("") : \'<div style="color:var(--muted);font-family:inherit">还没有日志 — 开始下载后这里记录事件时间线</div>\'}</div>`;',
   '  }',
   '  $("#dt-logs").hidden = curTab !== "logs";',
   '}'].join('\n'));

// ⑤ 详情 kv 加 ZIP 按钮 (SHA-256 行, 模板字符串)
ok('js-shaline', s.includes('<div class="kv"><span class="k">SHA-256</span><span>${shaCell(d)}</span></div>'));
s = s.replace('<div class="kv"><span class="k">SHA-256</span><span>${shaCell(d)}</span></div>',
  '<div class="kv"><span class="k">SHA-256</span><span>${shaCell(d)}${d.status === "done" && (d.path || "").toLowerCase().endsWith(".zip") ? ` <button class="btn" data-act="zipview" data-path="${esc(d.path)}" style="padding:2px 8px;font-size:11px">ZIP 内容</button>` : ""}</span></div>');

// ⑥ ZIP 预览委托 (nodeblock 前)
ok('js-nodeblock', s.includes('if (b.dataset.act === "nodeblock") {'));
s = s.replace('if (b.dataset.act === "nodeblock") {',
  ['  if (b.dataset.act === "zipview") {',
   '    // v0.25.0: ZIP 内容预览',
   '    try {',
   '      const items = await App.ZipPreview(b.dataset.path);',
   '      const rows = items.map(z => `<div style="display:flex;gap:8px;padding:4px 8px;border-bottom:1px solid var(--border);font-size:12px">',
   '        <span style="flex:1;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;direction:ltr">${esc(z.name)}</span>',
   '        <span style="color:var(--muted);flex:none">${fmtSize(z.size)}</span></div>`).join("");',
   '      showToastDialog("ZIP 内容 (" + items.length + " 个条目)", rows || "空压缩包");',
   '    } catch (err) { toast("预览失败: " + err); }',
   '    return;',
   '  }',
   '  if (b.dataset.act === "nodeblock") {'].join('\n'));

// ⑦ showToastDialog (插在 doneMark 前, 单一定义)
ok('js-donemark', s.includes('// doneMark: 完成态标签'));
s = s.replace('// doneMark: 完成态标签',
  ['// showToastDialog v0.25.0: 通用信息对话框 (ZIP 预览等)。',
   'function showToastDialog(title, html) {',
   '  const el = $("#zip-dlg");',
   '  if (!el) { toast(title); return; }',
   '  $("#zip-dlg-title").textContent = title;',
   '  $("#zip-dlg-body").innerHTML = html;',
   '  el.hidden = false;',
   '}',
   '',
   '// doneMark: 完成态标签'].join('\n'));

// ⑧ openBatch 显示抓取入口
ok('js-openbatch', s.includes('function openBatch(prefill) {'));
s = s.replace('function openBatch(prefill) {',
  'function openBatch(prefill) {\n  if ($("#batch-scrape-zone")) $("#batch-scrape-zone").hidden = !!prefill;');

// ⑨ 抓取逻辑 (batch-ok 前插)
ok('js-batchok', s.includes('$("#batch-ok").addEventListener("click", async () => {'));
s = s.replace('$("#batch-ok").addEventListener("click", async () => {',
  ['// 站点抓取 (v0.25.0): 网页 → 链接 → 勾选列表 (IDM Site Grabber 简版)',
   '$("#btn-scrape").addEventListener("click", async () => {',
   '  const pageURL = $("#scrape-url").value.trim();',
   '  if (!pageURL.startsWith("http")) { toast("填网页地址 (http/https)"); return; }',
   '  $("#scrape-status").textContent = "抓取中…";',
   '  try {',
   '    const links = await App.ScrapePage(pageURL);',
   '    if (!links || !links.length) { $("#scrape-status").textContent = "页面上没有提取到链接"; return; }',
   '    $("#scrape-status").textContent = "提取到 " + links.length + " 个链接";',
   '    $("#batch-urls").value = links.join("\\n");',
   '    setTimeout(batchParse, 100);',
   '  } catch (err) { $("#scrape-status").textContent = "抓取失败: " + err; }',
   '});',
   '$("#btn-scrape-back").addEventListener("click", () => {',
   '  $("#batch-scrape-zone").hidden = true;',
   '  $("#batch-input-zone").hidden = false;',
   '});',
   '$("#zip-dlg-close").addEventListener("click", () => { $("#zip-dlg").hidden = true; });',
   '$("#batch-ok").addEventListener("click", async () => {'].join('\n'));

fs.writeFileSync('frontend/dist/app.js', s);
console.log('FE V25 OK');
