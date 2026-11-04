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
let files = [];                   // 文件库条目 (当前目录)
let tasks = [];                   // 任务快照 (轮询)
let curView = "dl";
let curTaskId = null;
let curTab = "ov";
let defaultDir = "";
let saveDir = "";                 // 实际使用的下载目录
let libPath = "";                 // 文件库当前目录 (相对下载根)
let pollTimer = null;

const $ = (s) => document.querySelector(s);
const $$ = (s) => Array.from(document.querySelectorAll(s));
const esc = (s) => { const d = document.createElement("div"); d.textContent = s == null ? "" : String(s); return d.innerHTML; };
const fmtSize = (b) => b >= GB ? (b / GB).toFixed(2) + " GB" : b >= MB ? (b / MB).toFixed(0) + " MB" : b + " B";
const fmtEta = (sec) => { if (!isFinite(sec) || sec < 0) return "--"; const m = Math.floor(sec / 60), s = Math.round(sec % 60); return m + " 分 " + s + " 秒"; };

let toastTimer = null;
function toast(msg) {
  $("#toast-text").textContent = msg;
  $("#toast").classList.add("show");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => $("#toast").classList.remove("show"), 2200);
}

// notify: 系统通知 (下载完成时弹一条, 窗口不在前台也能看到)。
function notify(title, body) {
  try {
    const rt = window.runtime;
    if (rt && rt.NotificationsRequest) {
      rt.NotificationsRequest({ id: "afd-" + Date.now(), title: title, body: body });
    }
  } catch (e) { /* 不支持就当没通知 */ }
}

// ---- 视图门控 ----
// 下载器永远是主界面: 下载页任何时候都可见。连接 AFD 服务器只是设置里的
// 一项 —— 连上后多出「文件库」入口, 服务器上的文件成为一个下载源。
function applyMode() {
  const cluster = session.mode === "cluster";
  // 侧栏: 无服务器时隐藏「文件库」
  $$('[data-view="lib"]').forEach(b => { b.hidden = !cluster; });
  // 标题栏徽章: 普通下载器不显示"游客模式"字样; 连上服务器才显示
  const badge = $("#mode-badge");
  if (cluster) {
    const n = (session.servers || []).length;
    badge.innerHTML = '<span class="dot ok-dot"></span>' + esc("已连接 " + n + " 台服务器");
  } else {
    badge.innerHTML = "";
  }
  renderSettings();
  renderFoot();
}

// ---- 导航 ----
function showView(v) {
  curView = v;
  $$(".navbtn").forEach(b => b.classList.toggle("active", b.dataset.view === v));
  ["dl", "lib", "set"].forEach(x => { $("#view-" + x).hidden = (x !== v); });
  $("#view-detail").hidden = true;
}
$$(".navbtn").forEach(b => b.addEventListener("click", () => {
  if (b.hidden) return;
  showView(b.dataset.view);
  if (b.dataset.view === "lib") refreshLibrary(libPath);
}));

// ---- 连接服务器 (设置页) ----
$("#srv-connect").addEventListener("click", connectServer);
$("#srv-pass").addEventListener("keydown", (e) => { if (e.key === "Enter") connectServer(); });
async function connectServer() {
  const base = $("#srv-base").value.trim().replace(/\/+$/, "");
  const user = $("#srv-user").value.trim();
  const pass = $("#srv-pass").value;
  if (!base || !user || !pass) {
    $("#srv-err").textContent = "请填写服务器地址、账号和密码";
    return;
  }
  $("#srv-err").textContent = "连接中...";
  try {
    session = await App.Login(base, user, pass);
    $("#srv-err").textContent = "";
    $("#srv-pass").value = "";
    toast("已连接 " + (session.servers || []).length + " 台服务器");
    applyMode();
    if (curView === "lib") refreshLibrary(libPath);
  } catch (err) {
    $("#srv-err").textContent = String(err).replace(/^错误: /, "");
  }
}

// ---- 侧栏底部 (已连接服务器数; 无服务器时为空) ----
function renderFoot() {
  const fd = $("#foot-dispatch");
  if (!fd) return;
  const n = (session.servers || []).length;
  if (n > 0) {
    fd.innerHTML = '<span class="ico-sm">⇄</span>已连接 ' + n + ' 台服务器';
  } else {
    fd.innerHTML = "";
  }
}

// ---- 文件库 (多服务器同名文件合并, 支持子目录) ----
let libFiles = [];   // 当前目录的全部条目
let libQuery = "";   // 搜索关键字

async function refreshLibrary(relPath) {
  if (session.mode !== "cluster") { files = []; return; }
  libPath = relPath || "";
  const tb = $("#lib-body");
  let view;
  try {
    view = await App.FileLibrary(libPath);
  } catch (err) {
    tb.innerHTML = `<tr><td colspan="4" class="empty">${esc(String(err))}</td></tr>`;
    return;
  }
  libFiles = view.entries || [];
  renderCrumbs(libPath);
  $("#lib-sub").textContent = (session.servers || []).length + " 台服务器 · " +
    (view.truncated ? `条目过多, 仅显示前 ${view.total} 项` : "下载根实时视图");
  renderLibrary();
}

// renderLibrary: 渲染当前目录 (带搜索过滤)。
function renderLibrary() {
  const tb = $("#lib-body");
  if (!tb) return;
  const q = libQuery.trim().toLowerCase();
  files = q
    ? libFiles.filter(f => (f.name || "").toLowerCase().includes(q))
    : libFiles.slice();
  if (!files.length) {
    tb.innerHTML = `<tr><td colspan="4" class="empty">${q ? "没有匹配的文件" : "此目录为空"}</td></tr>`;
    return;
  }
  tb.innerHTML = files.map(f => {
    const srcs = (f.sources || []).map(s => s.server);
    const tag = srcs.length > 1
      ? '<span class="proto" style="color:var(--ok)">' + srcs.length + ' 源</span>'
      : '<span class="proto">1 源</span>';
    if (f.is_dir) {
      return '<tr><td class="fname" title="' + esc(f.path) + '"><span class="ico">▤</span> ' + esc(f.name) + '</td>' +
        '<td class="num">—</td><td class="num">' + esc(f.mod_time || "") + '</td>' +
        '<td><div class="rowbtns" style="justify-content:flex-end">' + tag +
        '<button class="btn" data-lib-open="' + esc(f.path) + '" style="padding:4px 10px">打开</button>' +
        '</div></td></tr>';
    }
    return '<tr><td class="fname" title="' + esc(f.path) + '">' + esc(f.name) + '</td>' +
      '<td class="num">' + fmtSize(f.size) + '</td>' +
      '<td class="num">' + esc(f.mod_time || "") + '</td>' +
      '<td><div class="rowbtns" style="justify-content:flex-end">' +
      tag +
      '<button class="btn primary" data-lib-dl="' + esc(f.path) + '" style="padding:4px 10px">多源下载</button>' +
      '</div></td></tr>';
  }).join("");
}

// renderCrumbs: 目录面包屑 (下载根 / 子目录逐级)。
function renderCrumbs(p) {
  const box = $("#lib-crumbs");
  if (!box) return;
  const parts = p ? p.split("/").filter(Boolean) : [];
  let html = '<button class="crumb" data-lib-open="">下载根</button>';
  let acc = "";
  parts.forEach(seg => {
    acc = acc ? acc + "/" + seg : seg;
    const target = acc;
    html += '<span class="crsep">›</span><button class="crumb" data-lib-open="' + esc(target) + '">' + esc(seg) + '</button>';
  });
  box.innerHTML = html;
}

document.body.addEventListener("click", async (e) => {
  const open = e.target.closest("[data-lib-open]");
  if (open) {
    refreshLibrary(open.dataset.libOpen);
    return;
  }
  const dl = e.target.closest("[data-lib-dl]");
  if (dl) {
    try {
      await App.BuildMultiSourceTask(dl.dataset.libDl, saveDir, 8);
      toast("任务已创建 · 多源并发下载");
      showView("dl");
      await pollTasks();
    } catch (err) { toast("创建失败: " + err); }
    return;
  }
  const cp = e.target.closest("[data-copy]");
  if (cp) { copyText(cp.dataset.copy); return; }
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
// 源是动态的 (不再是硬编码 SZ/HK) — 进度条按各源实际贡献分段着色。
const SRC_COLORS = ["sz", "hk", "one", "alt"];
function srcColor(i) { return SRC_COLORS[i % SRC_COLORS.length]; }
// srcStatsOf: 统一各页的来源口径 —— v0.8.4 起以 per_node (实际供数节点,
// 含面板 302 调度指过去的集群节点) 做字节账; health (配置源) 只按 label
// 匹配补降级/停用徽标, 没直接出过力的配置源补 0 行保住徽标。旧数据没有
// per_node 时整体回落 health。条、图例、来源表三处必须同序同色,
// 否则名字会配上别的源的色块 (v0.8.2 修的错位)。
function srcStatsOf(d) {
  const per = d.per_node || [];
  const health = d.health || [];
  if (!per.length) {
    return health.map(h => ({ label: h.label, bytes: h.bytes, segs: h.segs, speed: h.speed, fails: h.fails || 0, down: !!h.down }));
  }
  const rows = per.map(p => {
    const h = health.find(x => x.label === p.label);
    return { label: p.label, bytes: p.bytes, segs: p.segs, speed: h ? h.speed : undefined, fails: h ? (h.fails || 0) : 0, down: h ? !!h.down : false, discovered: !h };
  });
  for (const h of health) {
    if (!rows.some(x => x.label === h.label)) {
      rows.push({ label: h.label, bytes: 0, segs: 0, speed: h.speed, fails: h.fails || 0, down: !!h.down, discovered: false });
    }
  }
  return rows;
}
// srcSpeedOf: 来源表速度列 —— 引擎实测 EWMA 优先, 旧数据回落按字节占比摊。
function srcSpeedOf(p, d) {
  return (typeof p.speed === "number" && p.speed > 0)
    ? p.speed.toFixed(1)
    : (d.speed * p.bytes / Math.max(1, d.done)).toFixed(1);
}
function taskRow(d) {
  const pct = d.size > 0 ? (d.done / d.size) * 100 : 0;
  const stats = srcStatsOf(d);
  const multi = stats.length > 1 || (d.sources || []).length > 1;
  // 进度条: 每个源一段, 宽度 = 该源贡献占已下载的比例
  let bar = "";
  if (multi && stats.length) {
    bar = stats.map((p, i) => {
      const w = d.done > 0 ? (p.bytes / d.done) * pct : 0;
      return `<div class="seg ${srcColor(i)}" style="width:${w.toFixed(2)}%"></div>`;
    }).join("");
  } else {
    bar = `<div class="seg one" style="width:${pct.toFixed(2)}%"></div>`;
  }
  const stat = d.status === "down" ? `${fmtSize(d.done)} / ${fmtSize(d.size)} · ${pct.toFixed(1)}%`
    : d.status === "paused" ? `已暂停 · ${pct.toFixed(1)}%`
    : d.status === "error" ? `失败 · ${pct.toFixed(1)}%`
    : d.status === "queued" ? `排队中 · ${pct.toFixed(1)}%`
    : "完成";
  const btns = d.status === "down"
    ? `<button class="ibtn" data-act="pause" data-id="${d.id}" title="暂停">❚❚</button>`
    : `<button class="ibtn" data-act="resume" data-id="${d.id}" title="继续">▶</button>`;
  const errLine = d.status === "error" ? `<div class="contrib" style="color:var(--danger)">${esc(d.error || "")} · 点继续重试</div>` : "";
  const contrib = stats.length
    ? stats.map((p, i) => `<span><span class="sw ${srcColor(i)}"></span>${esc(p.label)} <b>${fmtSize(p.bytes)}</b> · ${p.segs} 段</span>`).join("") +
      (d.status === "down" ? `<span>${d.conns} 连接 · ${d.speed.toFixed(1)} MB/s</span>` : "")
    : `<span>${(d.sources || []).length || 1} 源 · ${d.status === "down" ? d.conns + " 连接 · " + d.speed.toFixed(1) + " MB/s" : ""}</span>`;
  return `<div class="card drow" data-open="${d.id}">
    <div class="top"><span class="proto">${esc(d.proto)}</span>
    <span class="fname" title="${esc(d.name)}">${esc(d.name)}</span>
    <span class="size">${stat}</span>
    <div class="rowbtns">${btns}<button class="ibtn" data-act="remove" data-id="${d.id}" title="移除">✕</button></div></div>
    <div class="bar">${bar}</div>
    <div class="contrib">${contrib}<span style="margin-left:auto;color:var(--brand)">详情 ›</span></div>${errLine}</div>`;
}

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
  $("#dt-status").textContent = d.status === "down" ? `下载中 · ${d.speed.toFixed(1)} MB/s`
    : d.status === "paused" ? "已暂停"
    : d.status === "queued" ? "排队中"
    : d.status === "error" ? "失败" : "完成";
  $$(".dtab").forEach(t => {
    t.classList.toggle("active", t.dataset.dt === curTab);
    t.setAttribute("aria-selected", t.dataset.dt === curTab ? "true" : "false");
  });

  // 源是动态的 — 概览/来源/分块 三页统一用 srcStatsOf (同序同色, v0.8.2)
  const srcStats = srcStatsOf(d);
  const srcLabels = srcStats.length ? srcStats.map(p => p.label) : (d.sources || []);
  const stats = srcStats;
  const multi = srcLabels.length > 1;
  const healthCell = (s) => s.down
    ? '<span style="color:var(--danger)">已停用</span>'
    : s.fails > 0
      ? '<span style="color:var(--warn)">降级中</span>'
      : '<span class="badge-on"><span class="dot ok-dot"></span>供流中</span>';

  if (curTab === "ov") {
    let bar = "";
    if (multi && stats.length) {
      bar = stats.map((p, i) => {
        const w = d.done > 0 ? (p.bytes / d.done) * pct : 0;
        return `<div class="seg ${srcColor(i)}" style="width:${w.toFixed(2)}%"></div>`;
      }).join("");
    } else {
      bar = `<div class="seg one" style="width:${pct.toFixed(2)}%"></div>`;
    }
    $("#dt-ov").innerHTML = `<div class="card">
      <div class="bar" style="height:10px">${bar}</div>
      <div class="contrib" style="margin-top:9px">
        ${stats.length
          ? stats.map((p, i) => `<span><span class="sw ${srcColor(i)}"></span>${esc(p.label)} <b>${fmtSize(p.bytes)}</b></span>`).join("")
          : `<span>${srcLabels.length || 1} 源</span>`}
        <span style="margin-left:auto"><b>${pct.toFixed(1)}%</b> · ${fmtSize(d.done)} / ${fmtSize(d.size)}</span></div></div>
      <div class="card"><div class="kvgrid">
        <div class="kv"><span class="k">类型</span><span>${esc(d.proto)}</span></div>
        <div class="kv"><span class="k">状态</span><span>${d.status === "down" ? "下载中 · " + d.conns + " 连接" : esc(d.status)}</span></div>
        <div class="kv"><span class="k">速度</span><span>${d.speed.toFixed(1)} MB/s</span></div>
        <div class="kv"><span class="k">剩余时间</span><span>${d.status === "down" && d.speed > 0 ? fmtEta((d.size - d.done) / (d.speed * MB)) : "--"}</span></div>
        <div class="kv"><span class="k">来源数</span><span>${srcLabels.length || 1}</span></div>
        <div class="kv"><span class="k">保存位置</span><span style="user-select:text">${esc(d.path)} <button class="btn" data-act="opendir" data-path="${esc(d.path)}" style="padding:2px 8px;font-size:11px">打开目录</button></span></div>
        <div class="kv"><span class="k">创建时间</span><span>${esc(d.created)}</span></div>
      </div></div>
      ${d.error ? `<div class="card" style="color:var(--danger)">${esc(d.error)}</div>` : ""}`;
  }
  $("#dt-ov").hidden = curTab !== "ov";

  if (curTab === "nodes") {
    // 页签 = 「来源」— 单源用简洁卡片; 多源用表格 (逐源贡献 + 健康度)
    const used = srcStats.filter(p => p.bytes > 0 || p.segs > 0);
    if (srcLabels.length <= 1) {
      $("#dt-nodes").innerHTML = `<div class="card">
        <div class="kv"><span class="k">下载来源</span><span>${esc(used.length ? used.map(p => p.label).join(", ") : (srcLabels[0] || d.source || "—"))}</span></div>
        <div class="kv"><span class="k">来源数</span><span>${srcLabels.length || 1}</span></div>
        <div class="kv"><span class="k">已拉取</span><span>${fmtSize(d.done)} / ${fmtSize(d.size)}</span></div>
      </div>
      <div class="contrib" style="margin-top:10px"><span>单源 · ${d.conns} 连接分段</span></div>`;
    } else {
      const rows = srcStats.map((p, i) => `<tr>
      <td><b>${esc(p.label)}</b></td>
      <td>${p.discovered ? "302 调度节点" : "并发来源"}</td>
      <td class="num">${p.segs}</td>
      <td class="num">${srcSpeedOf(p, d)} MB/s</td>
      <td class="num">${fmtSize(p.bytes)}</td>
      <td style="width:180px"><div class="bar" style="height:6px"><div class="seg ${srcColor(i)}" style="width:${(p.bytes / Math.max(1, d.done) * 100).toFixed(1)}%"></div></div></td>
      <td>${healthCell(p)}</td></tr>`).join("");
      $("#dt-nodes").innerHTML = `<div class="card pad0"><table class="tbl">
      <thead><tr><th>来源</th><th>类型</th><th class="num">分段</th><th class="num">速度</th><th class="num">已拉取</th><th style="width:180px">贡献占比</th><th>状态</th></tr></thead>
      <tbody>${rows || '<tr><td colspan="7" class="empty">尚未开始下载, 暂无供流来源</td></tr>'}</tbody></table></div>
      <div class="contrib" style="margin-top:10px"><span>调度策略: 分段按来源轮转分配 · 每源提供字节最少优先 · 单源故障自动切换</span></div>`;
    }
  }
  $("#dt-nodes").hidden = curTab !== "nodes";

  if (curTab === "blocks") {
    const totalBlocks = d.chunks.length;
    const doneB = d.chunks.filter(c => c.done).length;
    // 块着色按来源下标 (与来源页签一致)
    const colorOf = (by) => {
      const i = srcLabels.indexOf(by);
      return i >= 0 ? srcColor(i) : "alt";
    };
    // 自适应拆段后段数可能上千 —— 网格别把界面拖垮 (上限 1200 格)
    const MAX_SHOWN = 1200;
    const shown = d.chunks.length > MAX_SHOWN ? d.chunks.slice(0, MAX_SHOWN) : d.chunks;
    const cells = shown.map((c, i) => {
      const cls = c.done ? colorOf(c.by) : (c.by ? "busy" : "");
      const tip = `块 #${i + 1} · ${Math.round(c.start / MB)}~${Math.round(c.end / MB)} MB · 来源 ${c.by || "等待"}`;
      return `<div class="blk ${cls}" title="${esc(tip)}"></div>`;
    }).join("");
    const legend = srcStats.length
      ? srcStats.map((p, i) => `<span><span class="sw ${srcColor(i)}"></span>${esc(p.label)} 已供块</span>`).join("")
      : '<span><span class="sw" style="background:var(--brand)"></span>已下载块</span>';
    const chunkMB = d.chunks.length ? Math.round((d.chunks[0].end - d.chunks[0].start + 1) / MB) : 0;
    const more = d.chunks.length > MAX_SHOWN ? `<span style="color:var(--warn)">仅显示前 ${MAX_SHOWN} 块</span>` : "";
    $("#dt-blocks").innerHTML = `<div class="card"><div class="blocks">${cells}</div>
      <div class="legend">${legend}
        <span><span class="sw busy"></span>下载中</span>
        <span><span class="sw" style="background:var(--track)"></span>等待</span>
        ${more}
        <span style="margin-left:auto">${doneB} / ${totalBlocks} 块 · 每块 ${chunkMB || 8} MB</span></div></div>`;
  }
  $("#dt-blocks").hidden = curTab !== "blocks";

  if (curTab === "links") {
    // 链接页签列**这个任务**的源 (逐源一行, 附各自贡献字节)
    const used = stats.filter(p => p.bytes > 0 || p.segs > 0);
    const rows = used.length
      ? used.map(p => `<div class="linkrow"><span class="llab">来源 ${esc(p.label)}</span><span class="lurl" style="direction:ltr">${esc(p.label)}</span><span class="lurl" style="flex:none;color:var(--muted)">${fmtSize(p.bytes)}</span></div>`).join("")
      : `<div class="linkrow"><span class="llab">来源</span><span class="lurl" style="direction:ltr;color:var(--muted)">${esc((d.sources || []).join(", ") || d.source || "—")}</span></div>`;
    $("#dt-links").innerHTML = `<div class="card">${rows}
      <div class="linkrow"><span class="llab">说明</span><span class="lurl" style="direction:ltr;color:var(--muted)">分段按来源轮转分配, 单源故障自动切换</span></div></div>`;
  }
  $("#dt-links").hidden = curTab !== "links";
}

// ---- 新建任务对话框 ----
function openDlg() {
  $("#new-dlg").hidden = false;
  $("#dlg-urls").value = "";
  $("#dlg-proto").textContent = "自动识别: 粘贴链接后检测";
  renderSaveDir();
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
  // 多源: 每行一个链接 → 一个任务带多个源, 分段摊给各源并发拉
  const lines = $("#dlg-urls").value.split(/\n/).map(s => s.trim()).filter(Boolean);
  if (!lines.length) { toast("请先粘贴下载链接"); return; }
  const bad = lines.filter(u => !u.startsWith("http"));
  if (bad.length) { toast("仅支持 http(s) 链接 (BT/FTP 规划中)"); return; }
  try {
    if (lines.length === 1) {
      await App.StartURL(lines[0], saveDir, 8);
      toast("任务已创建 · 分段下载已开始");
    } else {
      const sources = lines.map(u => {
        let host = u;
        try { host = new URL(u).host; } catch (e) {}
        return { url: u, label: host, kind: "url" };
      });
      // 任务名取第一条 URL 的文件名 (无扩展名会丢上下文; 取不到再回退)
      let name = "多源任务";
      try {
        const b = decodeURIComponent((new URL(lines[0]).pathname.split("/").pop() || ""));
        if (b) name = b;
      } catch (e) {}
      await App.StartMultiTask(name, sources, saveDir, 8);
      toast("任务已创建 · " + sources.length + " 源并发下载");
    }
    $("#new-dlg").hidden = true;
    showView("dl");
    await pollTasks();
  } catch (err) { toast("创建失败: " + err); }
});

// ---- 下载目录 ----
function renderSaveDir() {
  const txt = saveDir || defaultDir || "—";
  const el = $("#dlg-dir");
  if (el) el.textContent = txt;
  const set = $("#set-dir");
  if (set) set.textContent = txt;
}
async function pickDir() {
  try {
    const dir = await App.ChooseDir();
    if (!dir) return;
    await App.SetDownloadDir(dir);
    saveDir = dir;
    renderSaveDir();
    toast("下载目录已改为 " + dir);
  } catch (err) { toast("选择目录失败: " + err); }
}
$("#btn-chgdir").addEventListener("click", pickDir);
$("#dlg-chgdir").addEventListener("click", pickDir);

// ---- 设置 ----
function renderSettings() {
  const servers = session.servers || [];
  $("#set-servers").innerHTML = servers.length
    ? servers.map((s, i) => `<div class="setrow"><div><div class="lab">${esc(s.url)}</div><div class="desc">账号 ${esc(s.user || "")} · 会话 7 天</div></div>
       <button class="btn" type="button" data-disc="${esc(s.url)}">断开</button></div>`).join("")
    : '<div class="empty">未连接服务器 — 下面的表单可添加 AFD 服务器</div>';
  $$("#set-servers [data-disc]").forEach(b => b.addEventListener("click", async () => {
    try { await App.Disconnect(b.dataset.disc); } catch (e) {}
    session = await App.Session();
    applyMode();
    toast("已断开该服务器");
  }));
  // 预填上次用过的地址
  if (servers.length === 0) {
    try {
      const remembered = $("#srv-base").value;
      if (!remembered && window.__rememberedURL) $("#srv-base").value = window.__rememberedURL;
    } catch (e) {}
  }
}

// 设置项: 同时下载任务数 / 分段大小 (真正落到引擎配置)。
function bindSetting(id, fn) {
  const el = $(id);
  if (!el) return;
  el.addEventListener("change", async () => {
    try { await fn(el.value); toast("已保存"); }
    catch (err) { toast("保存失败: " + err); }
  });
}
bindSetting("#set-conns", (v) => App.SetMaxConcurrent(parseInt(v, 10) || 0));
bindSetting("#set-chunk", (v) => App.SetChunkMB(parseInt(v, 10) || 8));
// 锁定入口节点: checkbox 走 change + checked (非 value), 单独绑。
const pinEl = $("#set-pin");
if (pinEl) pinEl.addEventListener("change", async () => {
  try { await App.SetPinEntry(pinEl.checked); toast(pinEl.checked ? "已锁定入口节点 (只影响新建任务)" : "已取消锁定入口节点"); }
  catch (err) { toast("保存失败: " + err); }
});
// 节点测速: 并发实测各集群节点从当前网络的吞吐 (v0.8.9)。
const stBtn = $("#btn-speedtest");
if (stBtn) stBtn.addEventListener("click", async () => {
  stBtn.disabled = true;
  stBtn.textContent = "测速中…";
  const box = $("#speed-results");
  box.hidden = false;
  box.innerHTML = '<div class="empty">正在联系各节点 (16MB 样本, 最长 20s)…</div>';
  try {
    const rows = await App.SpeedTestAll();
    box.innerHTML = rows.map(r => {
      const speed = r.mbps < 0
        ? '<span style="color:var(--danger)">失败</span>'
        : `<b style="color:${r.mbps >= 10 ? "var(--ok,var(--brand))" : r.mbps >= 1 ? "var(--warn,#e0a800)" : "var(--danger)"}">${r.mbps.toFixed(1)}</b> MB/s`;
      return `<div class="setrow"><div><div class="lab">${esc(r.name)}${r.self ? ' <span class="pill">入口</span>' : ""}</div><div class="desc">${esc(r.err || r.base || "")}</div></div><div>${speed}</div></div>`;
    }).join("");
  } catch (e) {
    box.innerHTML = `<div class="empty">测速失败: ${esc(String(e))}</div>`;
  }
  stBtn.disabled = false;
  stBtn.textContent = "重新测速";
});

// 文件库: 搜索 (本目录内过滤) 与刷新
$("#lib-search").addEventListener("input", function () {
  libQuery = this.value || "";
  renderLibrary();
});
$("#lib-refresh").addEventListener("click", () => refreshLibrary(libPath));

// ---- 轮询 ----
let pollBusy = false;
let lastStatus = {}; // 任务状态快照 → 用于"下载完成"提示
async function pollTasks() {
  if (pollBusy) return;
  pollBusy = true;
  try {
    tasks = await App.TaskStates();
    renderList();
    if (curView === "detail") renderDetail();
    // 状态跃迁 → 完成提示 (只提示"变成完成"的那一次)
    tasks.forEach(t => {
      const prev = lastStatus[t.id];
      if (prev && prev !== "done" && t.status === "done") {
        toast("「" + t.name + "」下载完成");
        notify("下载完成", t.name + " 已保存到 " + t.path);
      }
      lastStatus[t.id] = t.status;
    });
  } catch (e) {}
  pollBusy = false;
}

// ---- 行内操作 ----
document.body.addEventListener("click", (e) => {
  const b = e.target.closest("[data-act]");
  if (b) {
    const id = b.dataset.id;
    if (b.dataset.act === "pause") { App.PauseTask(id); }
    if (b.dataset.act === "resume") { App.ResumeTask(id); }
    if (b.dataset.act === "remove") { App.RemoveTask(id); toast("已移除任务"); }
    if (b.dataset.act === "opendir") {
      // 打开所在目录 (取文件所在目录, 不是文件本身)
      const p = b.dataset.path || "";
      const dir = p.replace(/[\\/][^\\/]*$/, "") || p;
      App.OpenDir(dir).catch(err => toast("打开目录失败: " + err));
    }
    return; // 别把点击按钮也当成打开详情
  }
  // 点任务卡片 → 详情 (v0.5.0 之前这张卡片没有处理器, 详情页根本进不去)
  const open = e.target.closest("[data-open]");
  if (open) { openDetail(open.dataset.open); }
});

// ---- 启动 ----
(async function init() {
  try { $("#app-ver").textContent = await App.Version(); } catch (e) {}
  try { defaultDir = await App.DefaultDir(); } catch (e) {}
  saveDir = defaultDir;
  renderSaveDir();
  try {
    session = await App.Session();
  } catch (e) { session = { mode: "empty" }; }
  try {
    const st = await App.Settings();
    if (st) {
      saveDir = st.download_dir || saveDir;
      defaultDir = saveDir;
      renderSaveDir();
      const c = $("#set-conns"), ch = $("#set-chunk"), pin = $("#set-pin");
      if (c) c.value = String(st.max_concurrent || 0);
      if (ch) ch.value = String(st.chunk_mb || 8);
      if (pin) pin.checked = !!st.pin_entry;
    }
  } catch (e) {}
  try {
    const remembered = await App.RememberedURL();
    if (remembered) { window.__rememberedURL = remembered; $("#srv-base").value = remembered; }
  } catch (e) {}
  applyMode();
  renderList();
  renderSettings();
  renderFoot();
  if (session.mode === "cluster") { await refreshLibrary(libPath); }
  setInterval(async () => {
    await pollTasks();
    // 401 → 会话过期 → 弹登录页
    try {
      const expired = await App.Unauthorized();
      if (expired && session.mode === "cluster") {
        session = { mode: "empty" };
        applyMode();
        toast("服务器会话已过期, 请在设置里重新连接");
      }
    } catch (e) {}
  }, 600);
})();
