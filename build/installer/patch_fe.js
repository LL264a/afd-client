// patch_fe.js — v0.23.0 前端批量补丁
const fs = require('fs');
const ok = (label, cond) => { if (!cond) { console.log('MISS: ' + label); process.exit(1); } };

// ============ index.html ============
let h = fs.readFileSync('frontend/dist/index.html', 'utf8');

// ① 速度曲线 canvas (下载页 filterrow 后)
ok('h-chart', h.includes('class="filterrow"'));
h = h.replace(/(<div class="filterrow">[\s\S]*?<\/div>\n)/,
  `$1        <div class="card" id="speed-chart-card" style="padding:6px var(--sp-3) 2px">
          <canvas id="speed-chart" height="54" style="width:100%;display:block"></canvas>
        </div>\n`);

// ② 设置页: 重试/分类/代理行 + 站点库卡 + 导入导出按钮 (插在「关闭按钮行为」前)
ok('h-setrow', h.includes('<div class="setrow"><div><div class="lab">关闭按钮行为</div>'));
h = h.replace('<div class="setrow"><div><div class="lab">关闭按钮行为</div>',
  `<div class="setrow"><div><div class="lab">失败自动重试</div><div class="desc">任务级失败按 1/5/15 分钟退避自动重启 (0 = 关)</div></div>
            <select class="tselect" id="set-retrymax" style="width:110px;height:32px">
              <option value="0">关闭</option><option value="1">1 次</option><option value="2">2 次</option>
              <option value="3">3 次 (默认)</option><option value="5">5 次</option><option value="10">10 次</option>
            </select></div>
          <div class="setrow"><div><div class="lab">分类自动归档</div><div class="desc">按扩展名归类到下载根子目录 (压缩/视频/音乐/图片/文档/程序); 仅未手动指定目录时生效</div></div>
            <label style="display:flex;align-items:center"><input type="checkbox" id="set-autocat" style="accent-color:var(--brand);width:18px;height:18px"></label></div>
          <div class="setrow"><div><div class="lab">代理</div><div class="desc">空 = 系统环境变量; direct = 直连; 或 http(s)://host:port / socks5://host:port (保存后重启生效)</div></div>
            <div style="display:flex;gap:8px;flex:1;max-width:380px">
              <input class="tinput" id="set-proxy" style="flex:1;height:32px" placeholder="http://127.0.0.1:7890 或 direct">
              <button class="btn" id="btn-proxy-save" style="padding:2px 10px;font-size:11px">保存</button>
            </div></div>
          <div class="setrow"><div><div class="lab">任务清单</div><div class="desc">导出未完成任务到文件 / 从文件导入 (合并, 同 ID 跳过)</div></div>
            <div style="display:flex;gap:8px">
              <button class="btn" id="btn-tasks-export" style="padding:2px 10px;font-size:11px">导出</button>
              <button class="btn" id="btn-tasks-import" style="padding:2px 10px;font-size:11px">导入</button>
            </div></div>
          <div class="setrow"><div><div class="lab">关闭按钮行为</div>`);

// ③ 站点认证库卡 (设置页尾部: srv-base 表单后)
ok('h-siteanchor', h.includes('id="srv-base"'));
h = h.replace('</table>\n          </div>\n        </div>\n      </div>\n\n\n      <div id="view-hist" hidden>',
  `</table>
          </div>
          <div style="margin-top:12px">
            <div class="flabel"><span>站点认证库 — 按 host 记请求头, 新任务自动带 (防盗链站点只填一次)</span></div>
            <div id="siteauth-list" style="margin:6px 0"></div>
            <div style="display:flex;gap:8px;align-items:flex-start">
              <input class="tinput" id="siteauth-host" placeholder="host:port (如 dl.example.com)" style="width:220px;height:32px;flex:none">
              <textarea class="tarea" id="siteauth-headers" rows="2" style="flex:1;min-height:32px;font-family:Consolas,monospace" placeholder="Referer: https://example.com/&#10;User-Agent: Mozilla/5.0"></textarea>
              <button class="btn" id="btn-siteauth-save" style="padding:4px 10px;font-size:11px;flex:none">保存</button>
            </div>
          </div>
        </div>
      </div>


      <div id="view-hist" hidden>`);

// ④ 调度面板: 队列管理区 (定时任务列表后)
ok('h-schedtasks', h.includes('id="sched-tasks"'));
h = h.replace('<div id="sched-tasks" style="max-height:180px;overflow-y:auto;border:1px solid var(--border);border-radius:var(--r-md);padding:4px;margin-bottom:12px"></div>',
  `<div id="sched-tasks" style="max-height:150px;overflow-y:auto;border:1px solid var(--border);border-radius:var(--r-md);padding:4px;margin-bottom:12px"></div>
        <div class="flabel"><span>下载队列 (每队列独立并发; main = 默认主队列)</span><span class="pill" id="sched-q-cnt">0 个</span></div>
        <div id="sched-queues" style="margin-bottom:10px"></div>
        <div style="display:flex;gap:8px;align-items:center;margin-bottom:12px">
          <input class="tinput" id="sched-q-name" placeholder="队列名" style="width:140px;height:30px">
          <input class="tinput" id="sched-q-limit" placeholder="并发 (0=不限)" style="width:110px;height:30px">
          <button class="btn" id="sched-q-add" style="padding:3px 10px;font-size:11px">添加队列</button>
        </div>`);

fs.writeFileSync('frontend/dist/index.html', h);

// ============ app.js ============
let s = fs.readFileSync('frontend/dist/app.js', 'utf8');

// ① 失败通知 + ② 速度曲线采样: pollTasks 内注入
ok('js-poll', s.includes('pollBusy = false;'));
s = s.replace('pollBusy = false;',
  `// v0.23.0 失败系统通知: 检测 error 转换 (poll 驱动, 托盘也生效)
  for (const t of tasks) {
    if (t.status === "error" && !errorNotified.has(t.id)) {
      errorNotified.add(t.id);
      notify("下载失败: " + (t.name || ""), (t.error || "").slice(0, 120));
    }
    if (t.status !== "error") errorNotified.delete(t.id);
  }
  // v0.23.0 全局速度曲线采样
  const spd = tasks.filter(t => t.status === "down").reduce((a, t) => a + (t.speed || 0), 0);
  speedHist.push(spd);
  if (speedHist.length > 240) speedHist.shift();
  drawSpeedChart();
  pollBusy = false;`);
s = s.replace('// ---- 行内操作 ----',
  `// v0.23.0: 失败通知去重 + 全局速度曲线
const errorNotified = new Set();
const speedHist = [];
function drawSpeedChart() {
  const cv = $("#speed-chart");
  if (!cv || $("#view-dl").hidden) return;
  const dpr = window.devicePixelRatio || 1;
  const W = cv.clientWidth || 600, H = 54;
  if (cv.width !== W * dpr) { cv.width = W * dpr; cv.height = H * dpr; }
  const g = cv.getContext("2d");
  g.setTransform(dpr, 0, 0, dpr, 0, 0);
  g.clearRect(0, 0, W, H);
  const peak = Math.max(1, ...speedHist);
  // 网格基线
  g.strokeStyle = "rgba(128,140,160,.25)"; g.lineWidth = 1;
  g.beginPath(); g.moveTo(0, H - 8); g.lineTo(W, H - 8); g.stroke();
  // 曲线 (最近 240 个采样, 1s 一个)
  const n = speedHist.length;
  if (n >= 2) {
    g.strokeStyle = "#5b8cff"; g.lineWidth = 1.6; g.beginPath();
    for (let i = 0; i < n; i++) {
      const x = W - (n - 1 - i) * (W / 239);
      const y = (H - 10) - (speedHist[i] / peak) * (H - 16);
      i === 0 ? g.moveTo(x, y) : g.lineTo(x, y);
    }
    g.stroke();
    // 渐变填充
    g.lineTo(W, H - 8); g.lineTo(W - (n - 1) * (W / 239), H - 8); g.closePath();
    g.fillStyle = "rgba(91,140,255,.12)"; g.fill();
  }
  g.fillStyle = "rgba(140,150,168,.9)"; g.font = "10px Segoe UI";
  g.fillText("峰值 " + peak.toFixed(1) + " MB/s", 4, 11);
}

// ---- 行内操作 ----`);

// ③ 设置页绑定 + 回显
ok('js-schedel', s.includes('function refreshSchedNow()'));
s = s.replace('function refreshSchedNow() {',
  `// v0.23.0 设置绑定: 重试/分类/代理/站点库/导入导出
function bindV23Settings() {
  const rm = $("#set-retrymax"), ac = $("#set-autocat"), px = $("#set-proxy");
  if (rm) rm.addEventListener("change", async () => { try { await App.SetAutoRetryMax(parseInt(rm.value, 10) || 0); toast("已保存"); } catch (e) { toast("失败: " + e); } });
  if (ac) ac.addEventListener("change", async () => { try { await App.SetAutoCategory(ac.checked); toast(ac.checked ? "分类归档已开启 (对新任务生效)" : "分类归档已关闭"); } catch (e) { toast("失败: " + e); } });
  if (px && !px.dataset.bound) {
    px.dataset.bound = "1";
    $("#btn-proxy-save").addEventListener("click", async () => {
      try { await App.SetProxyURL(px.value.trim()); toast("代理已保存 (重启客户端后生效)"); } catch (e) { toast("失败: " + e); }
    });
  }
  const sb = $("#btn-siteauth-save");
  if (sb && !sb.dataset.bound) {
    sb.dataset.bound = "1";
    sb.addEventListener("click", async () => {
      const host = $("#siteauth-host").value.trim(), hd = $("#siteauth-headers").value.trim();
      if (!host || !hd) { toast("host 与请求头都要填"); return; }
      try { await App.SetSiteAuth(host, hd); toast("站点认证已保存 (新任务自动带)"); $("#siteauth-host").value = ""; $("#siteauth-headers").value = ""; renderSiteAuths(); } catch (e) { toast("失败: " + e); }
    });
    $("#siteauth-list").addEventListener("click", async (e) => {
      const b = e.target.closest("[data-sadel]");
      if (b) { try { await App.RemoveSiteAuth(b.dataset.sadel); renderSiteAuths(); } catch (err) { toast("失败: " + err); } }
    });
    $("#btn-tasks-export").addEventListener("click", async () => {
      try { const p = await App.ExportTasksDialog(); if (p) toast("已导出: " + p); } catch (e) { toast("导出失败: " + e); }
    });
    $("#btn-tasks-import").addEventListener("click", async () => {
      try { const n = await App.ImportTasksDialog(); if (n > 0) { toast("已导入 " + n + " 个任务 (暂停态, 点继续开始)"); pollTasks(); } } catch (e) { toast("导入失败: " + e); }
    });
  }
}
async function renderSiteAuths() {
  const el = $("#siteauth-list");
  if (!el) return;
  let items = [];
  try { items = await App.SiteAuths() || []; } catch (e) {}
  el.innerHTML = items.map(sa => \`
    <div style="display:flex;gap:8px;align-items:center;padding:4px 0;font-size:11.5px">
      <b>\${esc(sa.host)}</b>
      <span style="color:var(--muted);flex:1;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">\${esc(Object.keys(sa.headers || {}).map(k => k + ": " + sa.headers[k]).join(" · "))}</span>
      <button class="btn" data-sadel="\${esc(sa.host)}" style="padding:1px 8px;font-size:10px">删除</button>
    </div>\`).join("") || '<div style="color:var(--muted);font-size:11.5px">还没有站点 — 防盗链直链的 Referer/UA/Cookie 存这里, 新任务自动带</div>';
}
function refreshSchedNow() {`);

// 设置回显处调用
ok('js-setret', s.includes('if (schedEl) schedEl.value = st.speed_schedule || "";'));
s = s.replace('if (schedEl) schedEl.value = st.speed_schedule || "";',
  `if (schedEl) schedEl.value = st.speed_schedule || "";
      const rm = $("#set-retrymax"), ac = $("#set-autocat"), px = $("#set-proxy");
      if (rm) rm.value = String(st.auto_retry_max ?? 3);
      if (ac) ac.checked = !!st.auto_category;
      if (px) px.value = st.proxy_url || "";
      bindV23Settings();
      renderSiteAuths();`);

// ④ 调度面板队列管理
ok('js-schedq', s.includes('async function renderSched() {'));
s = s.replace('async function renderSched() {',
  `async function renderSched() {
  // 队列管理区
  try {
    const qs = await App.Queues() || [];
    $("#sched-q-cnt").textContent = qs.length + " 个";
    $("#sched-queues").innerHTML = qs.map(q => \`
      <div style="display:flex;gap:8px;align-items:center;padding:4px 6px;border-bottom:1px solid var(--border);font-size:12px">
        <b style="width:120px">\${esc(q.name)}</b>
        <span style="color:var(--muted);flex:1">\${tasks.filter(t => (t.queue || "main") === q.name && t.status !== "done").length} 个任务</span>
        <label style="color:var(--muted);font-size:11px">并发 <input class="tinput" data-qlimit="\${esc(q.name)}" value="\${q.max_concurrent || 0}" style="width:64px;height:26px;padding:0 6px"></label>
        \${q.name === "main" ? '<span class="pill">默认</span>' : '<button class="btn" data-qdel="\${esc(q.name)}" style="padding:1px 8px;font-size:10px">删除</button>'}
      </div>\`).join("");
  } catch (e) {}
  const sched = tasks.filter(t => t.status === "scheduled");`);
// 队列事件委托 (sched-queues)
ok('js-schedbtn', s.includes('$("#sched-speed-apply").addEventListener("click"'));
s = s.replace('$("#sched-speed-apply").addEventListener("click", async () => {',
  `$("#sched-queues").addEventListener("change", async (e) => {
  const inp = e.target.closest("[data-qlimit]");
  if (!inp) return;
  try { await App.SetQueueLimit(inp.dataset.qlimit, parseInt(inp.value, 10) || 0); toast("队列并发已更新"); renderSched(); } catch (err) { toast("失败: " + err); }
});
$("#sched-queues").addEventListener("click", async (e) => {
  const b = e.target.closest("[data-qdel]");
  if (!b) return;
  try { await App.RemoveQueue(b.dataset.qdel); toast("队列已删除 (任务回主队列)"); renderSched(); } catch (err) { toast("失败: " + err); }
});
$("#sched-q-add").addEventListener("click", async () => {
  const name = $("#sched-q-name").value.trim();
  if (!name) { toast("填队列名"); return; }
  try { await App.AddQueue(name, parseInt($("#sched-q-limit").value, 10) || 0); toast("队列已添加"); $("#sched-q-name").value = ""; renderSched(); } catch (err) { toast("失败: " + err); }
});
$("#sched-speed-apply").addEventListener("click", async () => {`);

// ⑤ 详情页队列 select (kvgrid 来源数行后)
ok('js-dtkv', s.includes('<div class="kv"><span class="k">来源数</span>'));
s = s.replace('<div class="kv"><span class="k">来源数</span><span>\${srcLabels.length || 1}</span></div>',
  `<div class="kv"><span class="k">来源数</span><span>\${srcLabels.length || 1}</span></div>
        <div class="kv"><span class="k">队列</span><span><select class="tselect" id="dt-queue" style="height:26px;font-size:11.5px" data-dtid="\${d.id}">\${(schedQueuesCache.length ? schedQueuesCache : [{ name: "main" }]).map(q => \`<option value="\${esc(q.name)}" \${(d.queue || "main") === q.name ? "selected" : ""}>\${esc(q.name)}</option>\`).join("")}</select></span></div>`);
ok('js-dtcache', s.includes('let batchItems = []'));
s = s.replace('let batchItems = []', 'let schedQueuesCache = [];\nlet batchItems = []');
// pollTasks 里刷新队列缓存 + 详情 select 变更委托
s = s.replace('  updateSchedBadge();',
  `  updateSchedBadge();
  App.Queues().then(qs => { schedQueuesCache = qs || []; }).catch(() => {});
  const dq = $("#dt-queue");
  if (dq && !dq.dataset.bound) {
    dq.dataset.bound = "1";
    dq.addEventListener("change", async () => {
      try { await App.SetTaskQueue(dq.dataset.dtid, dq.value); toast("已移到队列 " + dq.value); } catch (e) { toast("失败: " + e); }
    });
  }`);

fs.writeFileSync('frontend/dist/app.js', s);
console.log('FE PATCH OK');
