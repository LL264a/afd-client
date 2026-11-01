// app.js — AFD 客户端前端逻辑 (Wails 绑定: window.go.main.App.*)
"use strict";

const App = window.go.main.App;
const GB = 1 << 30, MB = 1 << 20;

let nodes = [];          // {name, url, online, version}
let files = [];          // 文件库
let tasks = [];          // 任务快照 (轮询)
let curView = "dl";
let curTaskId = null;
let curTab = "ov";
let defaultDir = "E:\\Download";
let pollTimer = null;

const $ = (s) => document.querySelector(s);
const $$ = (s) => Array.from(document.querySelectorAll(s));
const esc = (s) => { const d = document.createElement("div"); d.textContent = s == null ? "" : String(s); return d.innerHTML; };
const fmtSize = (b) => b >= GB ? (b / GB).toFixed(2) + " GB" : b >= MB ? (b / MB).toFixed(0) + " MB" : b + " B";
const hostLabel = (u) => { try { const h = new URL(u).host; const n = nodes.find(n => n.url && new URL(n.url).host === h); return n ? n.name : h; } catch (e) { return u || "?"; } };

let toastTimer = null;
function toast(msg) {
  $("#toast-text").textContent = msg;
  $("#toast").classList.add("show");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => $("#toast").classList.remove("show"), 2200);
}

// ---- 导航 ----
function showView(v) {
  curView = v;
  $$(".navbtn").forEach(b => b.classList.toggle("active", b.dataset.view === v));
  ["dl", "lib", "nodes", "set"].forEach(x => { $("#view-" + x).hidden = (x !== v); });
  $("#view-detail").hidden = true;
}
$$(".navbtn").forEach(b => b.addEventListener("click", () => showView(b.dataset.view)));

// ---- nodes ----
async function refreshNodes() {
  try { nodes = await App.Nodes(); } catch (e) { return; }
  $("#nav-node-cnt").textContent = nodes.filter(n => n.online).length;
  $("#hdr-nodes").textContent = nodes.filter(n => n.online).length;
  const online = nodes.filter(n => n.online);
  $("#gs-text").textContent = $("#gs-text").textContent; // speed 由任务轮询更新
  // 侧栏状态点
  nodes.forEach((n, i) => {
    const el = $("#dot-" + (i === 0 ? "sz" : "hk"));
    const ft = $("#foot-" + (i === 0 ? "sz" : "hk"));
    if (el) el.style.background = n.online ? "var(--ok)" : "var(--danger)";
    if (ft) ft.textContent = `${n.name} · ${n.online ? "在线 " + (n.version || "") : "离线"}`;
  });
  renderNodesPage();
  $("#hdr-nodes").textContent = online.length;
}

function renderNodesPage() {
  const g = $("#nodes-grid");
  if (!nodes.length) { g.innerHTML = '<div class="card empty">无节点配置</div>'; return; }
  g.innerHTML = nodes.map((n, i) => {
    const tag = i === 0 ? "SZ" : "HK";
    const loc = i === 0 ? "阿里云 · 上海" : "腾讯云 · 香港";
    const role = i === 0 ? "入口节点 · 调度器" : "调度候选 · 做种节点";
    return `<div class="card">
      <div class="head"><div class="flag ${tag.toLowerCase()}">${tag}</div>
      <div><div class="nm">${esc(loc)}</div><div class="loc">${role}</div></div>
      <span style="flex:1"></span>
      <span class="badge-on">${n.online ? '<span class="dot ok-dot"></span>在线' : '<span class="dot" style="background:var(--danger)"></span>离线'}</span></div>
      <div class="kv"><span class="k">地址</span><span style="user-select:text">${esc(n.url)}</span></div>
      <div class="kv"><span class="k">版本</span><span>${esc(n.version || (n.online ? "" : "—"))}</span></div>
      <div class="kv"><span class="k">角色</span><span>多源调度候选</span></div>
    </div>`;
  }).join("");
}

// ---- 文件库 ----
async function refreshFiles() {
  try { files = await App.ListFiles(""); } catch (e) {
    $("#lib-body").innerHTML = `<tr><td colspan="4" class="empty">加载失败: ${esc(String(e))}</td></tr>`;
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
      <button class="ibtn" data-lib-magnet="${esc(f.name)}" title="复制磁力链接">⊛</button>
      <button class="ibtn" data-lib-link="${esc(f.name)}" title="复制本节点直链">⧉</button>
    </div></td></tr>`).join("");
}

document.body.addEventListener("click", async (e) => {
  const dl = e.target.closest("[data-lib-dl]");
  if (dl) {
    try {
      await App.StartTask(dl.dataset.libDl, "", 8);
      toast("任务已创建 · 多源调度已接管");
      showView("dl");
      await pollTasks();
    } catch (err) { toast("创建失败: " + err); }
    return;
  }
  const mg = e.target.closest("[data-lib-magnet]");
  if (mg) { copyText("magnet:?xt=urn:btih:8b203ad482752868476191e93fb273e0efacd5bf&tr=" + encodeURIComponent(nodes.find(n => n.online)?.url || "") ); return; }
  const lk = e.target.closest("[data-lib-link]");
  if (lk) {
    const n = nodes.find(n => n.online);
    if (n) copyText(n.url.replace(/\/$/, "") + "/api/files/download?name=" + encodeURIComponent(lk.dataset.libLink));
    return;
  }
  const cp = e.target.closest("[data-copy]");
  if (cp) { copyText(cp.dataset.copy); }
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
  const szPct = d.done > 0 ? (perNodeBytes(d, "SZ") / d.done) * pct : 0;
  const hkPct = d.done > 0 ? (perNodeBytes(d, "HK") / d.done) * pct : 0;
  const stat = d.status === "down" ? `${fmtSize(d.done)} / ${fmtSize(d.size)} · ${pct.toFixed(1)}%`
    : d.status === "paused" ? `已暂停 · ${pct.toFixed(1)}%`
    : d.status === "error" ? `失败 · ${pct.toFixed(1)}%`
    : d.status === "queued" ? "排队中" : "完成";
  const btns = d.status === "down"
    ? `<button class="ibtn" data-act="pause" data-id="${d.id}" title="暂停">❚❚</button>`
    : `<button class="ibtn" data-act="resume" data-id="${d.id}" title="继续">▶</button>`;
  const errLine = d.status === "error" ? `<div class="contrib" style="color:var(--danger)">${esc(d.error || "")} · 点继续重试</div>` : "";
  return `<div class="card drow" data-open="${d.id}">
    <div class="top"><span class="proto">${esc(d.proto)}</span>
    <span class="fname" title="${esc(d.name)}">${esc(d.name)}</span>
    <span class="size">${stat}</span>
    <div class="rowbtns">${btns}<button class="ibtn" data-act="remove" data-id="${d.id}" title="移除">✕</button></div></div>
    <div class="bar"><div class="seg sz" style="width:${szPct.toFixed(2)}%"></div><div class="seg hk" style="width:${hkPct.toFixed(2)}%"></div></div>
    <div class="contrib">
      <span><span class="sw sz"></span>SZ <b>${fmtSize(perNodeBytes(d, "SZ"))}</b> · ${perNodeSegs(d, "SZ")} 段</span>
      <span><span class="sw hk"></span>HK <b>${fmtSize(perNodeBytes(d, "HK"))}</b> · ${perNodeSegs(d, "HK")} 段</span>
      ${d.status === "down" ? `<span>${d.conns} 连接 · ${d.speed.toFixed(1)} MB/s</span>` : ""}
      <span style="margin-left:auto;color:var(--brand)">详情 ›</span></div>${errLine}</div>`;
}
function perNodeBytes(d, label) { const p = (d.per_node || []).find(p => p.label === label); return p ? p.bytes : 0; }
function perNodeSegs(d, label) { const p = (d.per_node || []).find(p => p.label === label); return p ? p.segs : 0; }

function renderList() {
  const el = $("#dl-list");
  if (!tasks.length) { el.innerHTML = '<div class="card empty">暂无下载任务 · 从文件库点「多源下载」开始</div>'; }
  else { el.innerHTML = tasks.map(taskRow).join(""); }
  $("#nav-dl-cnt").textContent = tasks.filter(t => t.status !== "done").length;
  const sp = tasks.filter(t => t.status === "down").reduce((a, t) => a + t.speed, 0);
  $("#gs-text").textContent = sp.toFixed(1) + " MB/s";
}

// ---- 任务详情 ----
function openDetail(id) {
  curTaskId = id;
  showView("dl");
  $("#view-dl").hidden = true;
  $("#view-detail").hidden = false;
  renderDetail();
}
$("#btn-back").addEventListener("click", () => { $("#view-detail").hidden = true; $("#view-dl").hidden = false; });
$$(".dtab").forEach(t => t.addEventListener("click", () => { curTab = t.dataset.dt; renderDetail(); }));

function renderDetail() {
  const d = tasks.find(t => t.id === curTaskId);
  if (!d) { $("#view-detail").hidden = true; $("#view-dl").hidden = false; return; }
  const pct = d.size > 0 ? (d.done / d.size) * 100 : 0;
  $("#dt-name").textContent = d.name;
  $("#dt-name").title = d.name;
  $("#dt-status").textContent = d.status === "down" ? `下载中 · ${d.speed.toFixed(1)} MB/s` : d.status === "paused" ? "已暂停" : d.status === "error" ? "失败" : d.status === "queued" ? "排队中" : "完成";
  $$(".dtab").forEach(t => {
    t.classList.toggle("active", t.dataset.dt === curTab);
    t.setAttribute("aria-selected", t.dataset.dt === curTab ? "true" : "false");
  });

  const szB = perNodeBytes(d, "SZ"), hkB = perNodeBytes(d, "HK");
  const szPct = d.done > 0 ? (szB / d.done) * pct : 0;
  const hkPct = d.done > 0 ? (hkB / d.done) * pct : 0;

  if (curTab === "ov") {
    $("#dt-ov").innerHTML = `<div class="card">
      <div class="bar" style="height:10px"><div class="seg sz" style="width:${szPct.toFixed(2)}%"></div><div class="seg hk" style="width:${hkPct.toFixed(2)}%"></div></div>
      <div class="contrib" style="margin-top:9px">
        <span><span class="sw sz"></span>SZ <b>${fmtSize(szB)}</b></span>
        <span><span class="sw hk"></span>HK <b>${fmtSize(hkB)}</b></span>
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
  } else { $("#dt-ov").hidden = false; }
  $("#dt-ov").hidden = curTab !== "ov";

  if (curTab === "nodes") {
    const rows = (d.per_node || []).map(p => `<tr>
      <td><b>${esc(p.label)}</b> · ${esc(nodeLoc(p.label))}</td>
      <td>AFD v3.19.77</td>
      <td class="num">${Math.max(1, Math.round(p.segs / 3))}</td>
      <td class="num">${(d.speed * p.bytes / Math.max(1, szB + hkB)).toFixed(1)} MB/s</td>
      <td class="num">${fmtSize(p.bytes)}</td>
      <td style="width:180px"><div class="bar" style="height:6px"><div class="seg ${p.label.toLowerCase()}" style="width:${(p.bytes / Math.max(1, d.size) * 100).toFixed(1)}%"></div></div></td>
      <td><span class="badge-on"><span class="dot ok-dot"></span>供流中</span></td></tr>`).join("");
    $("#dt-nodes").innerHTML = `<div class="card pad0"><table class="tbl">
      <thead><tr><th>节点</th><th>客户端</th><th class="num">连接</th><th class="num">速度</th><th class="num">已拉取</th><th style="width:180px">节点进度</th><th>状态</th></tr></thead>
      <tbody>${rows || '<tr><td colspan="7" class="empty">暂无供流节点</td></tr>'}</tbody></table></div>
      <div class="contrib" style="margin-top:10px"><span>调度策略: 连接级轮询 · 每段独立 302</span><span>任一节点离线自动切另一台</span></div>`;
  }
  $("#dt-nodes").hidden = curTab !== "nodes";

  if (curTab === "blocks") {
    const totalBlocks = d.chunks.length;
    const doneB = d.chunks.filter(c => c.done).length;
    const cells = d.chunks.map((c, i) => {
      const cls = c.done ? (c.by === "HK" ? "hk" : "sz") : (c.by === "" ? "" : "busy");
      const tip = `块 #${i + 1} · ${Math.round(c.start / MB)}~${Math.round(c.end / MB)} MB · ${c.done ? "来源 " + c.by : c.by === "in-flight" ? "下载中" : "等待"}`;
      return `<div class="blk ${cls}" title="${esc(tip)}"></div>`;
    }).join("");
    $("#dt-blocks").innerHTML = `<div class="card"><div class="blocks">${cells}</div>
      <div class="legend">
        <span><span class="sw sz"></span>SZ 已供块</span>
        <span><span class="sw hk"></span>HK 已供块</span>
        <span><span class="sw busy"></span>下载中</span>
        <span><span class="sw" style="background:var(--track)"></span>等待</span>
        <span style="margin-left:auto">${doneB} / ${totalBlocks} 块 · 每块 8 MB</span></div></div>`;
  }
  $("#dt-blocks").hidden = curTab !== "blocks";

  if (curTab === "links") {
    const nm = encodeURIComponent(d.name);
    const links = nodes.filter(n => n.online).map(n =>
      `<div class="linkrow"><span class="llab">${esc(n.name)} 直链</span><span class="lurl">${esc(n.url.replace(/\/$/, ""))}/api/files/download?name=${nm}</span><button class="ibtn" data-copy="${esc(n.url.replace(/\/$/, "") + "/api/files/download?name=" + nm)}" title="复制">⧉</button></div>`).join("");
    $("#dt-links").innerHTML = `<div class="card">
      <div class="linkrow"><span class="llab">调度入口 (推荐)</span><span class="lurl">${esc(entryBase())}/api/files/download?name=${nm}</span><button class="ibtn" data-copy="${esc(entryBase())}/api/files/download?name=${nm}" title="复制">⧉</button></div>
      ${links}
      <div class="linkrow"><span class="llab">说明</span><span class="lurl" style="direction:ltr;color:var(--muted)">调度入口 = 多源: aria2 等多连接客户端自动从全部在线节点分段拉取</span></div>
    </div>`;
  }
  $("#dt-links").hidden = curTab !== "links";
}
function fmtEta(sec) { if (!isFinite(sec) || sec < 0) return "--"; const m = Math.floor(sec / 60), s = Math.round(sec % 60); return m + " 分 " + s + " 秒"; }
function entryBase() { const n = nodes.find(n => n.online); return n ? n.url.replace(/\/$/, "") : ""; }
function nodeLoc(label) { return label === "SZ" ? "阿里云上海" : label === "HK" ? "腾讯云香港" : label; }

// ---- 新建任务对话框 ----
function openDlg() {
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
  else if (v.startsWith("http")) badge.textContent = "自动识别: HTTP 多源 (SZ+HK)";
  else badge.textContent = "无法识别的协议";
});
$("#dlg-ok").addEventListener("click", async () => {
  const v = $("#dlg-urls").value.trim().split(/\n/)[0] || "";
  if (!v) { toast("请先粘贴下载链接"); return; }
  if (!v.startsWith("http")) { toast("该协议暂未支持 · 规划中"); return; }
  let name = "";
  try { name = decodeURIComponent((v.split("name=")[1] || "").split("&")[0]); } catch (e) {}
  if (!name) { toast("链接中未找到 name= 参数 (面板直链)"); return; }
  try {
    await App.StartTask(name, $("#dlg-dir").value || "", 8);
    $("#new-dlg").hidden = true;
    showView("dl");
    await pollTasks();
    toast("任务已创建 · 多源调度已接管");
  } catch (err) { toast("创建失败: " + err); }
});

// ---- 轮询 ----
let pollBusy = false;
async function pollTasks() {
  if (pollBusy) return;
  pollBusy = true;
  try {
    tasks = await App.TaskStates();
    renderList();
    if (curView === "dl" && !$("#view-detail").hidden) renderDetail();
  } catch (e) { /* 忽略单次轮询失败 */ }
  pollBusy = false;
}

// ---- 行内操作 (轮询重建 DOM, 用事件委托) ----
document.body.addEventListener("click", (e) => {
  const b = e.target.closest("[data-act]");
  if (!b) return;
  const id = b.dataset.id;
  if (b.dataset.act === "pause") { App.PauseTask(id); }
  if (b.dataset.act === "resume") { App.ResumeTask(id); }
  if (b.dataset.act === "remove") { App.RemoveTask(id); toast("已移除任务"); }
});

// ---- 设置页 ----
function renderSettings() {
  $("#set-dir").textContent = defaultDir;
  $("#set-conns").textContent = "8";
  $("#set-nodes").innerHTML = nodes.map(n =>
    `<div class="setrow"><div><div class="lab">${esc(n.name)} · ${esc(n.url)}</div><div class="desc">token 已保存 (不入库)</div></div>
     <span class="badge-on">${n.online ? '<span class="dot ok-dot"></span>在线' : '<span class="dot" style="background:var(--danger)"></span>离线'}</span></div>`).join("");
}
$("#btn-chgdir").addEventListener("click", () => toast("v0.2 暂在配置文件中设置"));

// ---- 启动 ----
(async function init() {
  try { $("#app-ver").textContent = await App.Version(); } catch (e) {}
  await refreshNodes();
  await refreshFiles();
  renderSettings();
  await pollTasks();
  setInterval(refreshNodes, 15000);
  setInterval(pollTasks, 600);
})();
