// app.js — AFD 客户端前端逻辑 (Wails 绑定: window.go.main.App.*)
//
// 模式门控 (服务端会话决定):
//   empty   未添加服务器 — 普通下载器: 零集群信息, 粘贴直链即可下载
//   cluster 已登录 — 解锁文件库 / 多源下载 / 节点显示
// 401 → 会话过期 → 弹回登录页。
"use strict";

const App = window.go.main.App;
const GB = 1 << 30, MB = 1 << 20;

let session = { mode: "empty" };  // SessionView
let nodes = [];                   // 登录态: 服务器自报集群成员
let files = [];                   // 登录态: 服务器文件库
let tasks = [];                   // 任务快照 (轮询)
let curView = "dl";
let curTaskId = null;
let curTab = "ov";
let defaultDir = "";
let pollTimer = null;

const $ = (s) => document.querySelector(s);
const $$ = (s) => Array.from(document.querySelectorAll(s));
const esc = (s) => { const d = document.createElement("div"); d.textContent = s == null ? "" : String(s); return d.innerHTML; };
const fmtSize = (b) => b >= GB ? (b / GB).toFixed(2) + " GB" : b >= MB ? (b / MB).toFixed(0) + " MB" : b + " B";
const hostLabel = (u) => { try { const h = new URL(u).host; return h; } catch (e) { return u || "?"; } };

let toastTimer = null;
function toast(msg) {
  $("#toast-text").textContent = msg;
  $("#toast").classList.add("show");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => $("#toast").classList.remove("show"), 2200);
}

// ---- 视图门控 ----
function applyMode() {
  const cluster = session.mode === "cluster";
  // 侧栏: 游客隐藏文件库/节点 ([hidden] CSS 规则兜底)
  $$('[data-view="lib"], [data-view="nodes"]').forEach(b => { b.hidden = !cluster; });
  // 标题栏模式徽章
  const badge = $("#mode-badge");
  if (cluster) {
    badge.innerHTML = '<span class="dot ok-dot"></span>' + esc("已登录 · " + (session.user || session.base || ""));
  } else {
    badge.innerHTML = '<span class="dot" style="background:var(--warn)"></span>游客模式 · 未登录';
  }
  // 多源调度相关静态元素: 仅登录态显示
  const hd = $("#hdr-dispatch"); if (hd) hd.hidden = !cluster;
  const fd = $("#foot-dispatch"); if (fd) fd.hidden = !cluster;
  // 主视图: 未登录 → 登录页
  $("#view-login").hidden = cluster;
  if (!cluster) {
    ["dl", "lib", "nodes", "set", "detail"].forEach(v => { const el = $("#view-" + v); if (el) el.hidden = true; });
    curView = "login";
    return;
  }
  // 登录态默认进下载页
  if (curView === "login") curView = "dl";
  $$("[data-view]").forEach(b => { if (b.dataset.view === curView) b.click(); });
  if (curView === "detail") { $("#view-detail").hidden = false; }
  renderFoot();
}

// ---- 导航 ----
function showView(v) {
  curView = v;
  $$(".navbtn").forEach(b => b.classList.toggle("active", b.dataset.view === v));
  ["dl", "lib", "nodes", "set"].forEach(x => { $("#view-" + x).hidden = (x !== v); });
  $("#view-detail").hidden = true;
}
$$(".navbtn").forEach(b => b.addEventListener("click", () => {
  if (b.hidden) return;
  showView(b.dataset.view);
  if (b.dataset.view === "lib") refreshFiles();
  if (b.dataset.view === "nodes") refreshClusterNodes();
}));

// ---- 登录 ----
$("#login-go").addEventListener("click", doLogin);
$("#login-pass").addEventListener("keydown", (e) => { if (e.key === "Enter") doLogin(); });
async function doLogin() {
  const base = $("#login-base").value.trim().replace(/\/+$/, "");
  const user = $("#login-user").value.trim();
  const pass = $("#login-pass").value;
  if (!base || !user || !pass) {
    $("#login-err").textContent = "请填写服务器地址、账号和密码";
    return;
  }
  $("#login-err").textContent = "登录中...";
  try {
    session = await App.Login(base, user, pass);
    $("#login-err").textContent = "";
    $("#login-pass").value = "";
    applyMode();
    toast("登录成功 · 已连接 " + (session.base || ""));
    await refreshAll();
  } catch (err) {
    $("#login-err").textContent = String(err).replace(/^错误: /, "");
  }
}
$("#btn-guest").addEventListener("click", () => {
  session = { mode: "empty" };
  applyMode();
  showView("dl");
  toast("游客模式 · 粘贴直链即可下载");
});

// 登出
const logoutBtn = document.createElement("button");
logoutBtn.className = "btn"; logoutBtn.type = "button"; logoutBtn.textContent = "登出";
logoutBtn.style.display = "none";
logoutBtn.id = "btn-logout";
$(".side").appendChild(logoutBtn);
logoutBtn.addEventListener("click", async () => {
  try { await App.Logout(); } catch (e) {}
  tasks = []; files = []; nodes = [];
  session = { mode: "empty" };
  applyMode(); renderList(); renderSettings();
  showView("dl");
  toast("已登出 · 回到普通下载器");
});

// ---- nodes ----
async function refreshNodes() {
  if (session.mode !== "cluster") { nodes = []; renderNodesPage(); renderFoot(); return; }
  try { nodes = await App.ClusterNodes(); } catch (e) { nodes = []; }
  $("#nav-node-cnt").textContent = nodes.length;
  renderNodesPage();
  renderFoot();
}
function renderNodesPage() {
  const g = $("#nodes-grid");
  if (session.mode !== "cluster") { g.innerHTML = ""; return; }
  const entry = session.base || "";
  g.innerHTML = `<div class="card">
    <div class="head"><div class="flag" style="background:rgba(91,140,255,.14);color:var(--brand)">SRV</div>
    <div><div class="nm">已连接服务器</div><div class="loc">${esc(session.base || "")}</div></div>
    <span style="flex:1"></span><span class="badge-on"><span class="dot ok-dot"></span>在线</span></div>
    <div class="kv"><span class="k">登录账号</span><span>${esc(session.user || "")}</span></div>
    <div class="kv"><span class="k">文件下载</span><span>多源调度 · 已启用</span></div>
    <div class="kv"><span class="k">集群成员</span><span>${nodes.length + 1} 节点</span></div>
  </div>` + nodes.map((n, i) => `<div class="card">
    <div class="head"><div class="flag" style="background:var(--surface-3);color:var(--muted)">${i + 1}</div>
    <div><div class="nm">${esc(n.name || "节点 " + (i + 1))}</div><div class="loc">${esc(n.addr || "")}</div></div>
    <span style="flex:1"></span>
    <span class="badge-on">${n.status === "online" ? '<span class="dot ok-dot"></span>在线' : '<span class="dot" style="background:var(--warn)"></span>' + esc(n.status)}</span></div>
    <div class="kv"><span class="k">角色</span><span>多源调度候选</span></div>
  </div>`).join("");
}
function renderFoot() {
  const cluster = session.mode === "cluster";
  $("#foot-sz").textContent = cluster ? "已登录 · " + (session.base || "").replace(/^https?:\/\//, "") : "未登录";
  $("#foot-hk").textContent = cluster ? "集群成员 " + (nodes.length + 1) : "添加服务器后解锁";
  $("#dot-sz").style.background = cluster ? "var(--ok)" : "var(--muted)";
  $("#dot-hk").style.display = cluster ? "" : "none";
}

// ---- 文件库 ----
async function refreshFiles() {
  if (session.mode !== "cluster") { files = []; return; }
  try { files = await App.ListFiles(); } catch (err) {
    $("#lib-body").innerHTML = `<tr><td colspan="4" class="empty">加载失败: ${esc(String(err))}</td></tr>`;
    return;
  }
  const tb = $("#lib-body");
  if (!files.length) { tb.innerHTML = '<tr><td colspan="4" class="empty">下载根为空</td></tr>'; return; }
  tb.innerHTML = files.map(f => `<tr>
    <td class="fname" title="${esc(f.name)}">${esc(f.name)}</td>
    <td class="num">${fmtSize(f.size)}</td>
    <td class="num">${esc(f.mod_time || "")}</td>
    <td><div class="rowbtns" style="justify-content:flex-end">
      <button class="btn primary" data-lib-dl="${esc(f.name)}" style="padding:4px 10px">多源下载</button>
    </div></td></tr>`).join("");
}

document.body.addEventListener("click", async (e) => {
  const dl = e.target.closest("[data-lib-dl]");
  if (dl) {
    try {
      await App.StartTask(dl.dataset.libDl, "", 8);
      toast("任务已创建 · 服务器多源调度已接管");
      showView("dl");
      await pollTasks();
    } catch (err) { toast("创建失败: " + err); }
    return;
  }
  const cp = e.target.closest("[data-copy]");
  if (cp) { copyText(cp.dataset.copy); return; }
  const urlBtn = e.target.closest("[data-start-url]");
  if (urlBtn) {
    try {
      await App.StartURL(urlBtn.dataset.startUrl, "", 8);
      toast("任务已创建 · 直链分段下载");
      showView("dl");
      await pollTasks();
    } catch (err) { toast("创建失败: " + err); }
  }
});

function copyText(s) {
  try { navigator.clipboard.writeText(s).then(() => toast("已复制到剪贴板"), () => fallbackCopy(s)); }
  catch (e) { fallbackCopy(s); }
}
function fallbackCopy(s) {
  const ta = document.createElement("textarea");
  ta.value = s; document.body.appendChild(ta); ta.select();
  try { document.execCommand("copy"); toast("已复制到剪贴板"); } catch (e) { toast("复制失败"); }
  ta.remove();
}

// ---- 下载任务 ----
function taskRow(d) {
  const pct = d.size > 0 ? (d.done / d.size) * 100 : 0;
  const isCluster = d.proto === "HTTP 多源";
  const szPct = isCluster && d.done > 0 ? (perNodeBytes(d, "SZ") / d.done) * pct : 0;
  const hkPct = isCluster && d.done > 0 ? (perNodeBytes(d, "HK") / d.done) * pct : 0;
  const stat = d.status === "down" ? `${fmtSize(d.done)} / ${fmtSize(d.size)} · ${pct.toFixed(1)}%`
    : d.status === "paused" ? `已暂停 · ${pct.toFixed(1)}%`
    : d.status === "error" ? `失败 · ${pct.toFixed(1)}%`
    : d.status === "queued" ? "排队中" : "完成";
  const btns = d.status === "down"
    ? `<button class="ibtn" data-act="pause" data-id="${d.id}" title="暂停">❚❚</button>`
    : `<button class="ibtn" data-act="resume" data-id="${d.id}" title="继续">▶</button>`;
  const errLine = d.status === "error" ? `<div class="contrib" style="color:var(--danger)">${esc(d.error || "")} · 点继续重试</div>` : "";
  const contrib = isCluster
    ? `<span><span class="sw sz"></span>SZ <b>${fmtSize(perNodeBytes(d, "SZ"))}</b> · ${perNodeSegs(d, "SZ")} 段</span>
       <span><span class="sw hk"></span>HK <b>${fmtSize(perNodeBytes(d, "HK"))}</b> · ${perNodeSegs(d, "HK")} 段</span>
       ${d.status === "down" ? `<span>${d.conns} 连接 · ${d.speed.toFixed(1)} MB/s</span>` : ""}`
    : `<span>单源直链 · ${d.status === "down" ? d.conns + " 连接 · " + d.speed.toFixed(1) + " MB/s" : ""}</span>`;
  return `<div class="card drow" data-open="${d.id}">
    <div class="top"><span class="proto">${esc(d.proto)}</span>
    <span class="fname" title="${esc(d.name)}">${esc(d.name)}</span>
    <span class="size">${stat}</span>
    <div class="rowbtns">${btns}<button class="ibtn" data-act="remove" data-id="${d.id}" title="移除">✕</button></div></div>
    <div class="bar"><div class="seg sz" style="width:${szPct.toFixed(2)}%"></div><div class="seg hk" style="width:${hkPct.toFixed(2)}%"></div></div>
    <div class="contrib">${contrib}<span style="margin-left:auto;color:var(--brand)">详情 ›</span></div>${errLine}</div>`;
}
function perNodeBytes(d, label) { const p = (d.per_node || []).find(p => p.label === label); return p ? p.bytes : 0; }
function perNodeSegs(d, label) { const p = (d.per_node || []).find(p => p.label === label); return p ? p.segs : 0; }

function renderList() {
  const el = $("#dl-list");
  if (!tasks.length) {
    el.innerHTML = session.mode === "cluster"
      ? '<div class="card empty">暂无下载任务 · 从文件库点「多源下载」开始</div>'
      : '<div class="card empty">暂无下载任务 · 点右上「新建任务」粘贴直链开始</div>';
  } else { el.innerHTML = tasks.map(taskRow).join(""); }
  $("#nav-dl-cnt").textContent = tasks.filter(t => t.status !== "done").length;
  const sp = tasks.filter(t => t.status === "down").reduce((a, t) => a + t.speed, 0);
  $("#gs-text").textContent = sp.toFixed(1) + " MB/s";
}

// ---- 任务详情 ----
function openDetail(id) {
  curTaskId = id;
  $("#view-dl").hidden = true;
  $("#view-detail").hidden = false;
  curView = "detail";
  renderDetail();
}
$("#btn-back").addEventListener("click", () => { $("#view-detail").hidden = true; $("#view-dl").hidden = false; curView = "dl"; });
$$(".dtab").forEach(t => t.addEventListener("click", () => { curTab = t.dataset.dt; renderDetail(); }));

function renderDetail() {
  const d = tasks.find(t => t.id === curTaskId);
  if (!d) { $("#view-detail").hidden = true; $("#view-dl").hidden = false; return; }
  const pct = d.size > 0 ? (d.done / d.size) * 100 : 0;
  $("#dt-name").textContent = d.name;
  $("#dt-name").title = d.name;
  $("#dt-status").textContent = d.status === "down" ? `下载中 · ${d.speed.toFixed(1)} MB/s` : d.status === "paused" ? "已暂停" : d.status === "error" ? "失败" : "完成";
  $$(".dtab").forEach(t => {
    t.classList.toggle("active", t.dataset.dt === curTab);
    t.setAttribute("aria-selected", t.dataset.dt === curTab ? "true" : "false");
  });

  const isCluster = d.proto === "HTTP 多源";
  const szB = perNodeBytes(d, "SZ"), hkB = perNodeBytes(d, "HK");
  const szPct = d.done > 0 && isCluster ? (szB / d.done) * pct : 0;
  const hkPct = d.done > 0 && isCluster ? (hkB / d.done) * pct : 0;

  if (curTab === "ov") {
    $("#dt-ov").innerHTML = `<div class="card">
      <div class="bar" style="height:10px"><div class="seg sz" style="width:${szPct.toFixed(2)}%"></div><div class="seg hk" style="width:${hkPct.toFixed(2)}%"></div></div>
      <div class="contrib" style="margin-top:9px">
        ${isCluster ? `<span><span class="sw sz"></span>SZ <b>${fmtSize(szB)}</b></span><span><span class="sw hk"></span>HK <b>${fmtSize(hkB)}</b></span>` : `<span>单源直链下载</span>`}
        <span style="margin-left:auto"><b>${pct.toFixed(1)}%</b> · ${fmtSize(d.done)} / ${fmtSize(d.size)}</span></div></div>
      <div class="card"><div class="kvgrid">
        <div class="kv"><span class="k">协议</span><span>${esc(d.proto)}</span></div>
        <div class="kv"><span class="k">状态</span><span>${d.status === "down" ? "下载中 · " + d.conns + " 连接" : esc(d.status)}</span></div>
        <div class="kv"><span class="k">速度</span><span>${d.speed.toFixed(1)} MB/s</span></div>
        <div class="kv"><span class="k">剩余时间</span><span>${d.status === "down" && d.speed > 0 ? fmtEta((d.size - d.done) / (d.speed * MB)) : "--"}</span></div>
        <div class="kv"><span class="k">保存位置</span><span style="user-select:text">${esc(d.path)}</span></div>
        <div class="kv"><span class="k">创建时间</span><span>${esc(d.created)}</span></div>
      </div></div>
      ${d.error ? `<div class="card" style="color:var(--danger)">${esc(d.error)}</div>` : ""}`;
  }
  $("#dt-ov").hidden = curTab !== "ov";

  if (curTab === "nodes") {
    const rows = (d.per_node || []).map(p => `<tr>
      <td><b>${esc(p.label)}</b></td>
      <td>${isCluster ? "AFD 服务端" : "直链服务器"}</td>
      <td class="num">${Math.max(1, Math.round(p.segs / 3))}</td>
      <td class="num">${(d.speed * p.bytes / Math.max(1, d.done)).toFixed(1)} MB/s</td>
      <td class="num">${fmtSize(p.bytes)}</td>
      <td style="width:180px"><div class="bar" style="height:6px"><div class="seg ${p.label === "HK" ? "hk" : "sz"}" style="width:${(p.bytes / Math.max(1, d.size) * 100).toFixed(1)}%"></div></div></td>
      <td><span class="badge-on"><span class="dot ok-dot"></span>供流中</span></td></tr>`).join("");
    $("#dt-nodes").innerHTML = `<div class="card pad0"><table class="tbl">
      <thead><tr><th>来源</th><th>服务端</th><th class="num">分段</th><th class="num">速度</th><th class="num">已拉取</th><th style="width:180px">来源进度</th><th>状态</th></tr></thead>
      <tbody>${rows || '<tr><td colspan="7" class="empty">暂无供流来源</td></tr>'}</tbody></table></div>
      <div class="contrib" style="margin-top:10px"><span>${isCluster ? "调度策略: 连接级轮询 · 每段独立 302 · 任一节点离线自动切换" : "单源直链 · 多连接分段"}</span></div>`;
  }
  $("#dt-nodes").hidden = curTab !== "nodes";

  if (curTab === "blocks") {
    const totalBlocks = d.chunks.length;
    const doneB = d.chunks.filter(c => c.done).length;
    const cells = d.chunks.map((c, i) => {
      const cls = c.done ? (c.by === "HK" ? "hk" : c.by === "SZ" ? "sz" : "alt") : (c.by ? "busy" : "");
      const src = c.by || (c.by === "" && c.done ? "直链" : "等待");
      const tip = `块 #${i + 1} · ${Math.round(c.start / MB)}~${Math.round(c.end / MB)} MB · 来源 ${c.by || src}`;
      return `<div class="blk ${cls}" title="${esc(tip)}"></div>`;
    }).join("");
    $("#dt-blocks").innerHTML = `<div class="card"><div class="blocks">${cells}</div>
      <div class="legend">
        ${isCluster ? '<span><span class="sw sz"></span>SZ 已供块</span><span><span class="sw hk"></span>HK 已供块</span>' : '<span><span class="sw" style="background:var(--brand)"></span>已下载块</span>'}
        <span><span class="sw busy"></span>下载中</span>
        <span><span class="sw" style="background:var(--track)"></span>等待</span>
        <span style="margin-left:auto">${doneB} / ${totalBlocks} 块 · 每块 8 MB</span></div></div>`;
  }
  $("#dt-blocks").hidden = curTab !== "blocks";

  if (curTab === "links") {
    const nm = encodeURIComponent(d.name);
    const links = isCluster
      ? nodes.filter(n => n.status === "online").map((n, i) =>
        `<div class="linkrow"><span class="llab">集群节点 ${i + 1}</span><span class="lurl">${esc(n.addr)}:${esc(String(8181 + i))}</span><button class="ibtn" data-copy="${esc(n.addr)}" title="复制">⧉</button></div>`).join("") +
        `<div class="linkrow"><span class="llab">说明</span><span class="lurl" style="direction:ltr;color:var(--muted)">集群内部分段由服务器 302 调度, 客户端无需手动选择</span></div>`
      : `<div class="linkrow"><span class="llab">直链</span><span class="lurl">${esc(d.source || "")}</span><button class="ibtn" data-copy="${esc(d.source || "")}" title="复制">⧉</button></div>`;
    $("#dt-links").innerHTML = `<div class="card">
      <div class="linkrow"><span class="llab">下载直链</span><span class="lurl">${esc(session.base || "")}/api/files/download?name=${nm}</span><button class="ibtn" data-copy="${esc((session.base || "") + "/api/files/download?name=" + nm)}" title="复制">⧉</button></div>
      ${links}
    </div>`;
  }
  $("#dt-links").hidden = curTab !== "links";
}

// ---- 新建任务对话框 ----
function openDlg() {
  if (session.mode !== "cluster") { toast("游客模式: 粘贴直链 URL 用下方按钮创建"); }
  $("#new-dlg").hidden = false;
  $("#dlg-urls").value = "";
  $("#dlg-proto").textContent = "自动识别: 粘贴链接后检测";
}
$("#btn-new").addEventListener("click", openDlg);
$("#dlg-cancel").addEventListener("click", () => { $("#new-dlg").hidden = true; });
$("#dlg-urls").addEventListener("input", function () {
  const v = this.value.trim(), badge = $("#dlg-proto");
  if (!v) { badge.textContent = "自动识别: 粘贴链接后检测"; return; }
  if (v.startsWith("magnet:")) badge.textContent = "自动识别: BT / 磁力";
  else if (v.startsWith("ftp://") || v.startsWith("sftp://")) badge.textContent = "自动识别: FTP / SFTP";
  else if (v.startsWith("http")) badge.textContent = "自动识别: HTTP 分段下载";
  else badge.textContent = "无法识别的协议";
});
$("#dlg-ok").addEventListener("click", async () => {
  const v = $("#dlg-urls").value.trim().split(/\n/)[0] || "";
  if (!v) { toast("请先粘贴下载链接"); return; }
  if (!v.startsWith("http")) { toast("该协议暂未支持 · 规划中"); return; }
  try {
    await App.StartURL(v, "", 8);
    $("#new-dlg").hidden = true;
    showView("dl");
    await pollTasks();
    toast("任务已创建 · 分段下载已开始");
  } catch (err) { toast("创建失败: " + err); }
});

// ---- 设置 ----
function renderSettings() {
  $("#set-dir").textContent = defaultDir || "E:\\Download";
  $("#set-nodes").innerHTML = session.mode === "cluster"
    ? `<div class="setrow"><div><div class="lab">${esc(session.base || "")}</div><div class="desc">登录账号 ${esc(session.user || "")} · 会话 7 天</div></div>
       <button class="btn" type="button" id="btn-logout-set">登出</button></div>`
    : '<div class="empty">未添加服务器 · 登录后显示</div>';
  const lo = $("#btn-logout-set");
  if (lo) lo.addEventListener("click", async () => {
    try { await App.Logout(); } catch (e) {}
    tasks = []; files = []; nodes = [];
    session = { mode: "empty" };
    applyMode(); renderList(); renderSettings();
    showView("dl"); toast("已登出 · 回到普通下载器");
  });
}

// ---- 轮询 ----
let pollBusy = false;
async function pollTasks() {
  if (pollBusy) return;
  pollBusy = true;
  try {
    tasks = await App.TaskStates();
    renderList();
    if (curView === "detail") renderDetail();
  } catch (e) {}
  pollBusy = false;
}

// ---- 行内操作 ----
document.body.addEventListener("click", (e) => {
  const b = e.target.closest("[data-act]");
  if (!b) return;
  const id = b.dataset.id;
  if (b.dataset.act === "pause") { App.PauseTask(id); }
  if (b.dataset.act === "resume") { App.ResumeTask(id); }
  if (b.dataset.act === "remove") { App.RemoveTask(id); toast("已移除任务"); }
});

// ---- 启动 ----
(async function init() {
  try { $("#app-ver").textContent = await App.Version(); } catch (e) {}
  try { defaultDir = await App.DefaultDir(); } catch (e) {}
  $("#dlg-dir").innerHTML = `<option value="">${esc(defaultDir || "默认")}</option>`;
  try {
    session = await App.Session();
  } catch (e) { session = { mode: "empty" }; }
  applyMode();
  renderList();
  renderSettings();
  renderFoot();
  if (session.mode === "cluster") { await refreshNodes(); await refreshFiles(); }
  setInterval(async () => {
    await pollTasks();
    // 401 → 会话过期 → 弹登录页
    try {
      const expired = await App.Unauthorized();
      if (expired && session.mode === "cluster") {
        session = { mode: "empty" };
        applyMode();
        toast("会话已过期, 请重新登录");
      }
    } catch (e) {}
  }, 600);
})();
