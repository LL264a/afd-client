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
let pollBusy = false;             // 任务轮询互斥 (v0.23.0 误删 → 任务列表永远不刷新)
let pollFailN = 0;                // 连续轮询失败计数 (v0.35.5: 失败可见化)

const $ = (s) => document.querySelector(s);
const $$ = (s) => Array.from(document.querySelectorAll(s));
// v0.30.1: 补引号转义 —— textContent→innerHTML 只转义 & < >, 属性插值
// (title="..." data-x="...") 可被双引号逃逸 (URL/文件名/服务器昵称可控)
const esc = (s) => { const d = document.createElement("div"); d.textContent = s == null ? "" : String(s); return d.innerHTML.replace(/"/g, "&quot;").replace(/'/g, "&#39;"); };
// ico: 动态行内嵌 SVG 图标 (sprite 见 index.html)
const ico = (name) => `<svg class="ic"><use href="#i-${name}"/></svg>`;
// parentDir: 取路径的父目录 (Windows \ 与 POSIX / 都认)。
const parentDir = (p) => { const s = String(p || ""); const i = Math.max(s.lastIndexOf("\\"), s.lastIndexOf("/")); return i > 0 ? s.slice(0, i) : s; };
// STATUS_LABEL: 全站统一的状态文案 (IDM 词汇)
const STATUS_LABEL = { down: "下载中", queued: "排队中", scheduled: "定时中", probing: "探测中", done: "下载完成", error: "下载失败", paused: "已暂停" };
const fmtSize = (b) => b >= GB ? (b / GB).toFixed(2) + " GB" : b >= MB ? (b / MB).toFixed(0) + " MB" : b + " B";
const fmtEta = (sec) => { if (!isFinite(sec) || sec < 0) return "--"; const t = Math.round(sec), m = Math.floor(t / 60), s = t % 60; return m + " 分 " + s + " 秒"; }; // 先取整再拆分位: 旧版 round(sec%60) 秒满 60 不进位 → 「0 分 60 秒」

// friendlyErr: 把后端/Go 的原始错误翻成人话 (v0.37.7)。
//
// 原来直接把 err 原文上屏, 普通用户看到的是一坨技术信息:
//   `Post "http://10.0.0.5:8080": dial tcp 10.0.0.5:8080: connectex: connection refused`
// 这类文本读不出"地址/端口写错了"或"连不上服务器", 反而让人怀疑软件坏了。
// 这里做常见错误的翻译, 认不出来的原样返回 (总比吞掉好)。
function friendlyErr(e) {
  const msg = String((e && e.message) || e || "");
  if (!msg) return "未知错误";
  const low = msg.toLowerCase();
  if (low.indexOf("connection refused") >= 0) return "连不上服务器 (地址或端口不对? 服务没开?)";
  if (low.indexOf("no such host") >= 0 || low.indexOf("dns") >= 0) return "域名解析不了 (检查地址拼写)";
  if (low.indexOf("timeout") >= 0 || low.indexOf("deadline exceeded") >= 0) return "连接超时 (网络不通或服务器无响应)";
  if (low.indexOf("certificate") >= 0 && low.indexOf("expired") >= 0) return "服务器证书已过期";
  if (low.indexOf("certificate") >= 0) return "服务器证书无效 (可能是自签证书或被拦截)";
  if (low.indexOf("connection reset") >= 0 || low.indexOf("eof") >= 0) return "连接被断开 (服务器中断了下载)";
  if (low.indexOf("no space") >= 0 || low.indexOf("disk") >= 0 && low.indexOf("full") >= 0) return "磁盘空间不足";
  if (low.indexOf("being used by another process") >= 0 || low.indexOf("used by another process") >= 0) return "文件被其它程序占用, 关掉那个程序再试";
  if (low.indexOf("access is denied") >= 0 || low.indexOf("permission") >= 0) return "没有权限 (试试以管理员身份运行)";
  if (low.indexOf("file exists") >= 0) return "文件已存在";
  if (low.indexOf("no such file") >= 0) return "文件不存在";
  return msg;
}

let toastTimer = null;
function toast(msg) {
  $("#toast-text").textContent = msg;
  $("#toast").classList.add("show");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => $("#toast").classList.remove("show"), 2200);
}

// showUpdateRebootBtn: 下载+验签成功后显示「重启升级」按钮 (v0.37.3 自动升级)。
// 点了它客户端会退出 → 替换器把新版换上去 → 自动重新拉起, 用户不用手动改文件。
function showUpdateRebootBtn(ver) {
  const rb = $("#btn-update-reboot");
  if (!rb) return;
  rb.textContent = "重启升级";
  rb.title = "重启客户端并自动安装 " + ver;
  rb.style.display = "";
  rb.disabled = false;
}

// updateProgress: 更新下载进度 (v0.37.4)。25MB+ 的包不给进度, 用户只能干等。
// 状态存在全局, 供事件回调与按钮点击处共用。
//
// v0.37.7: 用 downloading 标志判断"正在下载", 不再靠文案前缀 ——
// 原来的条件是 textContent.indexOf("下载中") === 0, 而点击处写的是
// "发现新版 X — 下载中…", 开头是"发现新版" → 条件永远为假, 进度一次都没显示过。
const updateProgress = { downloaded: 0, total: 0, t0: 0, downloading: false };

function fmtUpdateProgress() {
  const { downloaded, total, t0 } = updateProgress;
  if (!total) return "下载中…";
  const pct = Math.floor((downloaded / total) * 100);
  const mb = (downloaded / 1048576).toFixed(1);
  const totalMb = (total / 1048576).toFixed(1);
  // 平均速度: 刚开下载时速度不准, 前 0.5 秒不显示
  const secs = (Date.now() - t0) / 1000;
  if (secs < 0.5) return "下载中… " + pct + "% (" + mb + "/" + totalMb + " MB)";
  const speed = (downloaded / 1048576) / secs;
  return "下载中… " + pct + "% (" + mb + "/" + totalMb + " MB, " + speed.toFixed(1) + " MB/s)";
}

// notify: 系统通知 (下载完成时弹一条, 窗口不在前台也能看到)。
function notify(title, body) {
  try {
    const rt = window.runtime;
    if (rt && rt.SendNotification) {
      rt.SendNotification({ id: "afd-" + Date.now(), title: title, body: body });
    }
  } catch (e) { /* 不支持就当没通知 */ }}

// ---- 视图门控 ----
// 下载器永远是主界面: 下载页任何时候都可见。连接 AFD 服务器只是设置里的
// 一项 —— 连上后多出「文件库」入口, 服务器上的文件成为一个下载源。
function applyMode() {
  const cluster = session.mode === "cluster";
  // 侧栏: 无服务器时隐藏「集群」与「文件库」
  // 连接状态展示收口到集群页 (v0.14): 标题栏徽章/侧栏绿点已删
  $$('[data-view="lib"]').forEach(b => { b.hidden = !cluster; });
  $$('[data-view="cluster"]').forEach(b => { b.hidden = !cluster; });
  // v0.36.1: 模式切换 = 服务器集合变化 → 强制取新身份 (登录/断开/登出都过这里)
  refreshSrvProfiles(true).then(() => {
    if (curView === "set") renderSettings();
    if (curView === "lib") renderLibrary();
  });
  renderSettings();
}

// ---- 导航 ----
function showView(v) {
  curView = v;
  $$(".navbtn").forEach(b => b.classList.toggle("active", b.dataset.view === v));
  ["dl", "cluster", "lib", "hist", "set", "batch"].forEach(x => { $("#view-" + x).hidden = (x !== v); });
  if (v === "hist") renderHist();
  // v0.36.1: 进入 设置/文件库 前刷服务器身份 (头像/昵称到了就重渲染一次)
  if (v === "set" || v === "lib") {
    refreshSrvProfiles().then(() => {
      if (curView !== v) return;
      if (v === "set") renderSettings();
      if (v === "lib") renderLibrary();
    });
  }
  $("#view-detail").hidden = true;
  hideCtxMenu();
}
$$(".navbtn").forEach(b => b.addEventListener("click", () => {
  if (b.hidden) return;
  showView(b.dataset.view);
  if (b.dataset.view === "lib") refreshLibrary(libPath);
  if (b.dataset.view === "cluster") refreshCluster();
}));

// ---- 下载页搜索/筛选 (纯前端过滤) ----
let dlFilter = "all", dlQuery = "", dlSort = "";
// v0.36.0: 列表排序 (IDM 主列表同款) —— status 按进行中→排队→异常→完成的
// 干扰度排序, 同组内保持列表顺序 (稳定)。
const STATUS_RANK = { down: 0, probing: 0, queued: 1, scheduled: 1, paused: 2, error: 2, done: 3 };
const DL_SORTERS = {
  name: (a, b) => (a.name || "").localeCompare(b.name || "", "zh"),
  size: (a, b) => (b.size || 0) - (a.size || 0),
  speed: (a, b) => (b.speed || 0) - (a.speed || 0),
  status: (a, b) => (STATUS_RANK[a.status] ?? 9) - (STATUS_RANK[b.status] ?? 9),
};
$("#dl-sort").addEventListener("change", function () { dlSort = this.value; renderList(); });
// v0.36.0: 失败一键重试 + 清除已完成 (IDM 同款)
$("#dl-retry-failed").addEventListener("click", () => {
  const ids = tasks.filter(t => t.status === "error").map(t => t.id);
  ids.forEach(id => App.ResumeTask(id));
  toast("已重试 " + ids.length + " 个失败任务");
});
$("#dl-clear-done").addEventListener("click", () => {
  const ids = tasks.filter(t => t.status === "done").map(t => t.id);
  if (!ids.length) return;
  askDeleteConfirm(
    `将清除 ${ids.length} 个已完成任务的记录 (磁盘文件保留)。`,
    (delFile) => {
      Promise.allSettled(ids.map(id => App.RemoveTask(id, delFile))).then(rs => {
        const fails = rs.filter(r => r.status === "rejected").length;
        pollTasks();
        toast(fails ? `已清除 ${ids.length - fails.length} 条记录 · ${fails} 个文件删除失败` : `已清除 ${ids.length} 条记录`);
      });
    },
    "文件默认保留 — 勾选后才会删除磁盘上的已完成文件",
    true,
    { defaultFileChk: false });
});
$("#dl-search").addEventListener("input", function () { dlQuery = (this.value || "").trim().toLowerCase(); renderList(); });
$$("#dl-filters .fpill").forEach(b => b.addEventListener("click", () => {
  dlFilter = b.dataset.f;
  $$("#dl-filters .fpill").forEach(x => x.classList.toggle("active", x === b));
  renderList();
}));

// ---- 连接服务器 (设置页) ----
$("#srv-connect").addEventListener("click", connectServer);
$("#srv-pass").addEventListener("keydown", (e) => { if (e.key === "Enter") connectServer(); });
let srvConnecting = false;
async function connectServer() {
  const base = $("#srv-base").value.trim().replace(/\/+$/, "");
  const user = $("#srv-user").value.trim();
  const pass = $("#srv-pass").value;
  if (!base || !user || !pass) {
    $("#srv-err").textContent = "请填写服务器地址、账号和密码";
    return;
  }
  // v0.37.7: 连接期间禁用按钮 —— 原来按钮一直可点, 用户连点两三次会并发登录,
  // 后到的失败结果把先到的成功覆盖成错误, 没法判断当前到底连没连上
  if (srvConnecting) { toast("正在连接, 请稍候"); return; }
  srvConnecting = true;
  const btn = $("#srv-connect");
  const oldText = btn.textContent;
  btn.disabled = true;
  btn.textContent = "连接中…";
  $("#srv-err").textContent = "连接中...";
  try {
    session = await App.Login(base, user, pass);
    $("#srv-err").textContent = "";
    $("#srv-pass").value = "";
    toast("已连接 " + (session.servers || []).length + " 台服务器");
    applyMode();
    if (curView === "lib") refreshLibrary(libPath);
  } catch (err) {
    $("#srv-err").textContent = friendlyErr(err);
  } finally {
    srvConnecting = false;
    btn.disabled = false;
    btn.textContent = oldText;
  }
}

// ---- 侧栏底部绿点已随集群页下线 (连接状态收口到集群页) ----

// ---- 文件库行内按钮 / 双击行为 (v0.26.0 T6, R5) ----
// libInlineBtns: "all" 行内显示全部按钮 | "none" 行内只留勾选框
// dblClickAct:   "open" 双击打开文件 | "folder" 双击打开文件夹 | "none" 无动作
let libInlineBtns = "all";
let dblClickAct = "open";

// ---- 文件库 (多服务器同名文件合并, 支持子目录) ----
let libFiles = [];        // 服务器文件条目 (当前目录)
let libLocalFiles = [];   // 仅本地存在的文件 (当前目录, v0.14.3)
let libQuery = "";        // 搜索关键字
const locSel = new Set(); // 本地组勾选 (key = 本地绝对路径)
const srvSel = new Set(); // 服务器组勾选 (key = 相对路径)

// ---- 文件库排序 (v0.26.0 T3) ----
// libSort: key = null(默认顺序) | "name" | "size" | "time"; dir = 1 升 | -1 降。
//
// 默认顺序**不是**字典序 —— 用户要的是"下载完成顺序":
//   本地层: 按下载完成时间 (新完成的追加到末尾);
//   服务器层: 保持服务器返回顺序, 不动。
// 排序只在点表头后生效, 三态循环: 无 → 升 → 降 → 无 (回到默认)。
let libSort = { key: null, dir: 1 };
let libHist = new Map(); // 本地文件 → 下载完成时间 (ms); 键 = 规范化路径

const libHistKey = (p) => String(p || "").replace(/\\/g, "/").toLowerCase();
// tsOf: 完成时间 → 毫秒 (RFC3339 串或 epoch); 解析不了返回 0。
const tsOf = (v) => {
  if (v == null || v === "") return 0;
  if (typeof v === "number") return v;
  const t = Date.parse(v);
  return isNaN(t) ? 0 : t;
};

// loadLibHistory: 拉下载历史建"路径 → 完成时间/源地址"缓存。
//
// 历史只存"去凭证"的源地址 (安全), 凭据由引擎在重建任务时补回 (见
// App.RebuildDownload) —— 前端永远不碰 cookie。
async function loadLibHistory() {
  libHist = new Map();
  try {
    const list = (await App.History()) || [];
    for (const h of list) {
      if (!h || !h.path) continue;
      const ts = tsOf(h.finished_at);
      if (ts) libHist.set(libHistKey(h.path), { ts: ts, entry: h });
    }
  } catch (e) { /* 历史拿不到 → 全部当"外部放入"处理 */ }
}

// libFinishedAt: 本地文件的完成时间 (0 = 历史里没有 = 外部放入的)。
const libFinishedAt = (f) => (libHist.get(libHistKey(f.local_path || f.path)) || {}).ts || 0;

// libHistEntry: 本地文件对应的历史条目 (没有则 null)。
const libHistEntry = (f) => (libHist.get(libHistKey(f.local_path || f.path)) || {}).entry || null;

// libCmpName: 名字比较 (不区分大小写)。
function libCmpName(a, b) {
  const an = (a.name || "").toLowerCase(), bn = (b.name || "").toLowerCase();
  if (an === bn) return 0;
  return an < bn ? -1 : 1;
}

// libCompare: 按排序键比较。size=0 (目录/未知大小) 与空时间恒排尾, 不随升降序变。
function libCompare(a, b, key, dir) {
  if (key === "size") {
    const av = a.size || 0, bv = b.size || 0;
    if (av === 0 || bv === 0) {
      if (av === bv) return libCmpName(a, b);
      return av === 0 ? 1 : -1;
    }
    if (av === bv) return libCmpName(a, b);
    return (av - bv) * dir;
  }
  if (key === "time") {
    const av = a.mod_time || "", bv = b.mod_time || "";
    if (!av || !bv) {
      if (av === bv) return libCmpName(a, b);
      return av ? -1 : 1;
    }
    if (av === bv) return libCmpName(a, b);
    return (av < bv ? -1 : 1) * dir;
  }
  return libCmpName(a, b) * dir;
}

// sortLibRows: 按当前排序态整理一层 (纯内存, 不改引擎)。
function sortLibRows(rows, isLocal) {
  if (!libSort.key) {
    // 默认顺序: 服务器层保持服务器返回顺序; 本地层按下载完成时间
    if (!isLocal) return rows;
    return rows.slice().sort((a, b) => {
      const ta = libFinishedAt(a), tb = libFinishedAt(b);
      if (ta && tb) {
        if (ta !== tb) return ta - tb;
        return libCmpName(a, b);
      }
      if (ta) return -1; // 历史里有的在前
      if (tb) return 1;
      return libCmpName(a, b); // 外部放入的按名字升序
    });
  }
  return rows.slice().sort((a, b) => libCompare(a, b, libSort.key, libSort.dir));
}

// cycleLibSort: 表头点击三态循环 (无 → 升 → 降 → 无)。
function cycleLibSort(key) {
  if (libSort.key !== key) libSort = { key: key, dir: 1 };
  else if (libSort.dir === 1) libSort = { key: key, dir: -1 };
  else libSort = { key: null, dir: 1 };
  renderLibrary();
}

// renderLibSortIndicators: 当前排序列打 ▲/▼, 两层表头同步。
function renderLibSortIndicators() {
  $$("[data-lib-sort]").forEach(th => {
    const on = libSort.key === th.dataset.libSort;
    const ind = th.querySelector(".sortind");
    if (ind) ind.textContent = on ? (libSort.dir > 0 ? "▲" : "▼") : "";
    th.classList.toggle("sorted", on);
  });
}

// 表头点击 → 排序 (委托, 两层表头都生效)
document.body.addEventListener("click", (e) => {
  const th = e.target.closest("[data-lib-sort]");
  if (!th) return;
  cycleLibSort(th.dataset.libSort);
});

// libSeq: 文件库刷新序号 (v0.37.7) —— 两个并发请求乱序返回时, 旧响应会
// 覆盖新路径的数据 → 面包屑显示 B 目录、列表却是 A 目录的文件, 用户按列表
// 里的名字点下载就会下错文件。同 openConfirm/loadDetailExtra 的 seq 令牌做法。
let libSeq = 0;

async function refreshLibrary(relPath) {
  if (session.mode !== "cluster") { files = []; libFiles = []; libLocalFiles = []; return; }
  const mySeq = ++libSeq;
  const wantPath = relPath || "";
  libPath = wantPath;
  const tb = $("#lib-body");
  // 切换目录时先清空旧行 —— 原来保留上一个目录的内容直到新数据回来,
  // 用户看着像"点击没生效"
  tb.innerHTML = `<tr><td colspan="5" class="empty">加载中…</td></tr>`;
  let view;
  try {
    view = await App.FileLibrary(wantPath);
  } catch (err) {
    if (mySeq !== libSeq) return; // 已被更新的请求取代, 丢弃
    tb.innerHTML = `<tr><td colspan="5" class="empty">${esc(friendlyErr(err))}</td></tr>`;
    $("#lib-local-section").hidden = true;
    return;
  }
  if (mySeq !== libSeq) return; // 过期响应: 丢弃 (别覆盖新路径的显示)
  libFiles = view.entries || [];
  libLocalFiles = view.local_entries || [];
  await loadLibHistory();
  if (mySeq !== libSeq) return; // loadLibHistory 是 await, 期间又可能变了
  renderCrumbs(wantPath);
  const parts = [(session.servers || []).length + " 台服务器"];
  parts.push("服务器 " + libFiles.length);
  if (libLocalFiles.length) parts.push("本地 " + libLocalFiles.length);
  if (view.truncated) parts.push(`条目过多, 仅显示前 ${view.total} 项`);
  $("#lib-sub").textContent = parts.join(" · ");
  renderLibrary();
}

// ---- v0.36.1: 服务器身份缓存 (base → ServerCardView) ----
// 文件库 chip / 设置页行 共用的身份数据源; 引擎侧 ServerCards 有 30s 缓存,
// 这里再做 in-flight 互斥 + 界面触发 (进入 set/lib) + 60s 巡回。
let srvProfiles = {};      // base → {base, username, nickname, avatar_url, ok, version}
let srvProfilesBusy = false;
async function refreshSrvProfiles(force) {
  if (session.mode !== "cluster") {
    if (Object.keys(srvProfiles).length) srvProfiles = {};
    return;
  }
  if (srvProfilesBusy) return;
  srvProfilesBusy = true;
  try {
    const cards = (force && App.ServerCardsRefresh) ? await App.ServerCardsRefresh() : await App.ServerCards();
    const next = {};
    (cards || []).forEach(c => { if (c && c.base) next[c.base] = c; });
    srvProfiles = next;
  } catch (e) {} finally { srvProfilesBusy = false; }
}
// srvDisplayName: base 的展示名 —— 昵称 || 用户名 || 库显示名兜底。
function srvDisplayName(base, fallback) {
  const p = srvProfiles[base];
  return (p && (p.nickname || p.username)) || fallback || "服务器";
}
// srvAvatarHTML: 头像 (img 直挂面板公开端点) / 首字母彩色圆块兜底。
// 加载失败经 srvAvaFallback 切换 (集群页那种 onerror 只隐藏的留白模式不复用)。
function srvAvatarHTML(base, name, cls) {
  const p = srvProfiles[base];
  const nm = srvDisplayName(base, name);
  if (p && p.avatar_url) {
    return `<img class="${cls}" src="${esc(p.avatar_url)}" alt="" data-name="${esc(nm)}" onerror="srvAvaFallback(this)" title="${esc(base)}">`;
  }
  return `<span class="${cls} srv-ava-fallback" title="${esc(base)}">${esc((nm || "?").slice(0, 1).toUpperCase())}</span>`;
}
function srvAvaFallback(img) {
  const nm = (img.dataset && img.dataset.name) || "?";
  img.outerHTML = `<span class="${img.className} srv-ava-fallback">${esc(nm.slice(0, 1).toUpperCase())}</span>`;
}
// srvChipHTML: 文件库服务器行的身份 chip (小头像 + 显示名, title = base)。
function srvChipHTML(base, name) {
  return `<span class="srv-chip" title="${esc(base)}">${srvAvatarHTML(base, name, "srv-ava-xs")}<span class="srv-chip-name">${esc(srvDisplayName(base, name))}</span></span>`;
}

// renderLibrary: 渲染当前目录 (带搜索过滤; 服务器/本地两层分开显示 + 勾选批量删除, v0.14.6)。
function renderLibrary() {
  const tb = $("#lib-body");
  if (!tb) return;
  const q = libQuery.trim().toLowerCase();
  files = sortLibRows(q
    ? libFiles.filter(f => (f.name || "").toLowerCase().includes(q))
    : libFiles.slice(), false);
  const localShown = sortLibRows(q
    ? libLocalFiles.filter(f => (f.name || "").toLowerCase().includes(q))
    : libLocalFiles.slice(), true);

  // 勾选集剪枝: 只保留当前可见行的勾
  const srvVisible = new Set(files.map(f => f.path));
  for (const k of Array.from(srvSel)) if (!srvVisible.has(k)) srvSel.delete(k);
  const locVisible = new Set(localShown.map(f => f.local_path || f.path));
  for (const k of Array.from(locSel)) if (!locVisible.has(k)) locSel.delete(k);

  // 本地层 (有数据才显示区块)
  $("#lib-local-section").hidden = localShown.length === 0;

  // 行内按钮可整体隐藏 (设置项) —— 操作走右键菜单 / 双击兜底
  const inlineOff = libInlineBtns === "none";

  // 服务器层
  if (!files.length) {
    tb.innerHTML = `<tr><td colspan="6" class="empty">${q ? "没有匹配的文件" : "此目录为空"}</td></tr>`;
  } else {
    tb.innerHTML = files.map(f => {
    // v0.36.1: "N 源" 计数 pill → 服务器身份 chip (小头像 + 显示名, 悬停看地址)
    const tag = '<span class="srv-chips">' + (f.sources || []).map(s => srvChipHTML(s.url, s.server)).join("") + '</span>';
    // 状态列 (IDM 逻辑: 状态是一等公民) + 操作列只给一个上下文按钮
    let stCell = '<span class="st st-none">—</span>';
    let act = "";
    if (f.is_dir) {
      return '<tr data-lib-row="srv" data-lib-key="' + esc(f.path) + '"><td><input type="checkbox" class="srv-chk" data-path="' + esc(f.path) + '"' + (srvSel.has(f.path) ? " checked" : "") + '></td>' +
        '<td class="fname" title="' + esc(f.path) + '"><svg class="ic" style="color:var(--muted);margin-right:8px"><use href="#i-folder"/></svg>' + esc(f.name) + '</td>' +
        '<td class="num">—</td><td>' + stCell + '</td><td class="num">' + esc(f.mod_time || "") + '</td>' +
        '<td><div class="rowbtns" style="justify-content:flex-end">' + tag +
        (inlineOff ? "" :
        '<button class="btn" data-lib-open="' + esc(f.path) + '" style="padding:4px 10px">' + ico("folder-open") + '打开</button>' +
        '<button class="btn danger" data-lib-delsrv="' + esc(f.path) + '" style="padding:4px 10px">' + ico("trash") + '删除</button>') +
        '</div></td></tr>';
    }
    if (f.downloaded) {
      stCell = '<span class="st st-done">下载完成</span>';
      act = '<button class="btn primary" data-lib-openfile="' + esc(f.path) + '" data-lib-local="' + esc(f.local_path) + '" style="padding:4px 10px">' + ico("folder-open") + '打开文件</button>';
    } else if (f.task_id) {
      const st = f.task_status || "down";
      if (st === "down") {
        stCell = '<span class="st st-down">下载中 ' + (f.task_pct || 0).toFixed(0) + '%</span>';
      } else if (st === "error") {
        stCell = '<span class="st st-error">下载失败</span>';
        act = '<button class="btn" data-lib-retry="' + esc(f.task_id) + '" title="从断点恢复下载" style="padding:4px 10px">' + ico("refresh") + '重新下载</button>';
      } else if (st === "queued") {
        stCell = '<span class="st st-queue">排队中</span>';
      } else {
        stCell = '<span class="st st-paused">已暂停</span>';
      }
    } else {
      // 未下载 → 多源下载 (点一下就拉到本地)
      stCell = '<span class="st st-none">—</span>';
      act = '<button class="btn primary" data-lib-dl="' + esc(f.path) + '" style="padding:4px 10px">' + ico("download") + '多源下载</button>';
    }
    return '<tr data-lib-row="srv" data-lib-key="' + esc(f.path) + '"><td><input type="checkbox" class="srv-chk" data-path="' + esc(f.path) + '"' + (srvSel.has(f.path) ? " checked" : "") + '></td>' +
      '<td class="fname" title="' + esc(f.path) + '"><svg class="ic" style="color:var(--muted);margin-right:8px"><use href="#i-file"/></svg>' + esc(f.name) + '</td>' +
      '<td class="num">' + fmtSize(f.size) + '</td>' +
      '<td>' + stCell + '</td>' +
      '<td class="num">' + esc(f.mod_time || "") + '</td>' +
      '<td><div class="rowbtns" style="justify-content:flex-end">' +
      tag +
      (inlineOff ? "" : act +
      '<button class="btn danger" data-lib-delsrv="' + esc(f.path) + '" style="padding:4px 10px">' + ico("trash") + '删除</button>') +
      '</div></td></tr>';
    }).join("");
  }

  // 本地层渲染 (每行: 打开文件 + 打开文件夹 + 删除 — 管理功能)
  const ltb = $("#lib-local-body");
  ltb.innerHTML = localShown.map(f => {
    const key = f.local_path || f.path;
    const dir = parentDir(key);
    return '<tr data-lib-row="loc" data-lib-key="' + esc(key) + '"><td><input type="checkbox" class="loc-chk" data-path="' + esc(key) + '"' + (locSel.has(key) ? " checked" : "") + '></td>' +
    '<td class="fname" title="' + esc(key) + '"><svg class="ic" style="color:var(--muted);margin-right:8px"><use href="#i-file"/></svg>' + esc(f.name) + '</td>' +
    '<td class="num">' + fmtSize(f.size) + '</td>' +
    '<td class="num">' + esc(f.mod_time || "") + '</td>' +
    '<td><div class="rowbtns" style="justify-content:flex-end">' +
    (inlineOff ? "" :
    '<button class="btn primary" data-lib-openfile="' + esc(f.path) + '" data-lib-local="' + esc(f.local_path) + '" style="padding:4px 10px">' + ico("folder-open") + '打开文件</button>' +
    '<button class="btn" data-lib-opendir="' + esc(dir) + '" title="打开所在文件夹" style="padding:4px 10px">' + ico("folder") + '打开文件夹</button>' +
    // v0.35.1: 重命名原来只在右键菜单里 → 几乎没人发现得到; 给行内一个
    // 入口 (图标按钮, 与"打开文件夹/删除"同排)。
    '<button class="ibtn" data-lib-rename="' + esc(key) + '" data-lib-name="' + esc(f.name || "") + '" title="重命名">' + ico("file") + '</button>' +
    '<button class="btn danger" data-lib-delfile="' + esc(key) + '" style="padding:4px 10px">' + ico("trash") + '删除</button>') +
    '</div></td></tr>';
  }).join("");

  updateLibBatchUI();
  renderLibSortIndicators();
}

// updateLibBatchUI: 批量删除按钮/全选框状态 (两组独立, v0.14.6)。
function updateLibBatchUI() {
  const lb = $("#loc-delbatch"), sb = $("#srv-delbatch");
  if (lb) { lb.disabled = locSel.size === 0; lb.textContent = "删除所选" + (locSel.size ? " (" + locSel.size + ")" : ""); }
  if (sb) { sb.disabled = srvSel.size === 0; sb.textContent = "删除所选" + (srvSel.size ? " (" + srvSel.size + ")" : ""); }
  const ls = $("#loc-selall");
  if (ls) {
    const n = document.querySelectorAll(".loc-chk").length;
    ls.checked = n > 0 && locSel.size >= n;
    ls.indeterminate = locSel.size > 0 && locSel.size < n;
  }
  const ss = $("#srv-selall");
  if (ss) {
    const n = document.querySelectorAll(".srv-chk").length;
    ss.checked = n > 0 && srvSel.size >= n;
    ss.indeterminate = srvSel.size > 0 && srvSel.size < n;
  }
}

// ---- 文件库右键菜单 (IDM 同款, v0.26.0 T4) ----
const libLocalEntry = (key) => libLocalFiles.find(f => (f.local_path || f.path) === key);
const libSrvEntry = (key) => libFiles.find(f => f.path === key);

// syncSelChecks: 把选择集同步回行内勾选框 (右键选中行时用, 不整表重绘)。
function syncSelChecks() {
  document.querySelectorAll(".loc-chk").forEach(c => { c.checked = locSel.has(c.dataset.path); });
  document.querySelectorAll(".srv-chk").forEach(c => { c.checked = srvSel.has(c.dataset.path); });
  updateLibBatchUI();
}

// commonDir: 一组路径的共同上级目录 (多选时「打开文件夹」用)。
function commonDir(paths) {
  // v0.34.0: 按路径段比较 —— 旧版字符串前缀, C:\dl\ab 与 C:\dl\abc 的
  // "共同上级"会算成 C:\dl\ab (真值 C:\dl), 打开错误目录。
  const seg = (p) => p.split(/[\\/]+/).filter(Boolean).map(s => s.toLowerCase());
  const dirs = paths.map(parentDir).filter(Boolean);
  if (!dirs.length) return "";
  let common = seg(dirs[0]);
  for (const o of dirs) {
    const os = seg(o);
    let i = 0;
    while (i < common.length && i < os.length && common[i] === os[i]) i++;
    common = common.slice(0, i);
    if (!common.length) return "";
  }
  if (!common.length) return "";
  // 从首个路径按段重组 (保留原始大小写); Windows 盘符段补尾反斜杠
  const base = dirs[0].split(/[\\/]+/).filter(Boolean);
  const kept = base.slice(0, common.length);
  if (!kept.length) return "";
  if (/^[a-zA-Z]:$/.test(kept[0])) return kept.join("\\") + "\\";
  return (dirs[0].startsWith("/") ? "/" : "") + kept.join("/");
}

// deleteLocalFiles: 删除本地文件 (v0.34.0 起过确认框 —— 旧版即点即删,
// 与「破坏性操作一律确认」的家规冲突: 垃圾桶紧邻打开按钮, 误点即永久丢)。
// v0.36.0: 行内/右键/批量三份近似流程收敛于此 (行为差异只有文案, allSettled
// 等结果统一)。
function deleteLocalFiles(keys) {
  keys = [...keys];
  if (!keys.length) return;
  const nm = keys.length > 1 ? `所选的 ${keys.length} 个` : `「${String(keys[0]).split(/[\\/]/).pop() || keys[0]}」`;
  askDeleteConfirm(
    `将永久删除本地文件${nm}。`,
    async () => {
      const rs = await Promise.allSettled(keys.map(k => App.DeleteLocalFile(k)));
      const fail = rs.filter(r => r.status === "rejected").length;
      keys.forEach(k => locSel.delete(k));
      await refreshLibrary(libPath);
      toast(fail ? `已删除 ${keys.length - fail} 个 · ${fail} 个失败` : `已删除 ${keys.length} 个本地文件`);
    },
    "⚠ 此操作不可恢复 — 文件直接从磁盘删除, 不进回收站",
    false);
}

// deleteServerFiles: 删除服务器文件 (弹窗确认 —— 会连同集群所有节点一并删)。
// v0.36.0: 行内/批量两份收敛于此。
function deleteServerFiles(keys) {
  keys = [...keys];
  if (!keys.length) return;
  const nm = keys.length > 1 ? `所选的 ${keys.length} 个文件/目录` : `「${String(keys[0]).split("/").pop() || keys[0]}」`;
  askDeleteConfirm(
    `将从服务器删除${nm}。删除会连同集群所有节点上的副本一并移除，本地已下载的副本不受影响。`,
    async () => {
      const rs = await Promise.allSettled(keys.map(k => App.DeleteServerFile(k)));
      const fail = rs.filter(r => r.status === "rejected").length;
      keys.forEach(k => srvSel.delete(k));
      await refreshLibrary(libPath);
      toast(fail ? `已删除 ${keys.length - fail} 个 · ${fail} 个失败` : `已从服务器删除 ${keys.length} 个`);
    });
}

// claimActiveTask: "已在下载 → 认领定位" (v0.36.0: 确认框/剪贴板两份同形
// 逻辑收敛) —— 切到下载页打开进行中任务的详情。返回任务 id (无 = null)。
async function claimActiveTask(url) {
  try {
    const at = await App.ActiveTaskForURL(url);
    if (at && at.active) {
      showView("dl");
      await pollTasks();
      if (at.id) openDetail(at.id);
      toast("该链接正在下载中 · 已为你定位任务");
      return at.id;
    }
  } catch (e) {}
  return null;
}

// startInlineRename: 就地行内编辑改名 (Enter 提交 / Esc 取消 / 失焦取消)。
function startInlineRename(tr, key, curName) {
  const cell = tr.querySelector("td.fname");
  if (!cell) return;
  const old = cell.innerHTML;
  cell.innerHTML = '<input class="librename" type="text" style="width:100%;height:26px;font-size:12.5px;font-family:inherit">';
  const inp = cell.querySelector("input");
  if (!inp) { cell.innerHTML = old; return; }
  inp.value = curName;
  inp.focus();
  if (inp.select) inp.select();
  let done = false;
  const cancel = () => { if (done) return; done = true; cell.innerHTML = old; };
  const commit = async () => {
    if (done) return;
    done = true;
    const v = (inp.value || "").trim();
    if (!v || v === curName) { cell.innerHTML = old; return; }
    try {
      await App.RenameLocalFile(key, v);
      toast("已重命名为 " + v);
      await refreshLibrary(libPath);
    } catch (err) {
      toast("改名失败: " + err);
      cell.innerHTML = old;
    }
  };
  inp.addEventListener("keydown", (e) => {
    e.stopPropagation();
    if (e.key === "Enter") { e.preventDefault(); commit(); }
    else if (e.key === "Escape") { e.preventDefault(); cancel(); }
  });
  inp.addEventListener("blur", () => { setTimeout(cancel, 120); });
}

// showFileProps: 属性弹窗 (名称/大小/修改时间/完整路径/SHA-256)。
function showFileProps(kind, keys) {
  const rows = [];
  if (keys.length > 1) {
    const ents = keys.map(k => (kind === "loc" ? libLocalEntry(k) : libSrvEntry(k))).filter(Boolean);
    const total = ents.reduce((s, e) => s + (e.size || 0), 0);
    rows.push(["已选", keys.length + " 个文件"]);
    rows.push(["合计大小", fmtSize(total)]);
    rows.push(["文件", ents.slice(0, 8).map(e => e.name).join("、") + (ents.length > 8 ? " …" : "")]);
  } else {
    const e = kind === "loc" ? libLocalEntry(keys[0]) : libSrvEntry(keys[0]);
    if (!e) return;
    rows.push(["名称", e.name]);
    rows.push(["大小", fmtSize(e.size)]);
    rows.push(["修改时间", e.mod_time || "—"]);
    rows.push(["完整路径", e.local_path || e.path]);
    const h = kind === "loc" ? libHistEntry(e) : null;
    if (h && h.sha256) rows.push(["SHA-256", h.sha256]);
    if (h && h.proto) rows.push(["来源", h.proto]);
  }
  const body = $("#prop-body");
  if (!body) return;
  body.innerHTML = rows.map(([k, v]) =>
    '<div style="display:flex;gap:12px;padding:2px 0"><span style="color:var(--muted);width:78px;flex:none">' + esc(k) + '</span><span style="word-break:break-all">' + esc(v) + '</span></div>').join("");
  $("#prop-dlg").hidden = false;
}
$("#prop-close").addEventListener("click", () => { $("#prop-dlg").hidden = true; });

// buildLibCtxMenu: 文件库右键菜单项 (本地层 / 服务器层)。
function buildLibCtxMenu(kind, keys) {
  const items = [];
  const one = keys.length === 1;
  if (kind === "loc") {
    const f0 = libLocalEntry(keys[0]) || { name: keys[0], local_path: keys[0], path: keys[0] };
    const p0 = f0.local_path || f0.path;
    if (one) {
      items.push({ ico: "external", label: "打开", act: () => App.OpenPath(p0).catch(err => toast("打开失败: " + err)) });
      items.push({ ico: "settings", label: "打开方式…", act: () => App.OpenWith(p0).catch(err => toast("打开方式失败: " + err)) });
    }
    items.push({
      ico: "folder-open",
      label: one ? "打开文件夹" : "打开文件夹 (共同上级)",
      act: () => App.OpenDir(one ? parentDir(p0) : commonDir(keys)).catch(err => toast("打开文件夹失败: " + err)),
    });
    if (one) {
      items.push({
        ico: "file", label: "重命名",
        act: () => {
          const tr = document.querySelector('tr[data-lib-row="loc"][data-lib-key="' + CSS.escape(keys[0]) + '"]');
          if (tr) startInlineRename(tr, keys[0], f0.name || "");
        },
      });
    }
    // 重新下载: 用历史记录里的源地址重建任务 (没下过的文件没有源 → 置灰)
    const h0 = libHistEntry(f0);
    const srcs = (h0 && h0.source_urls) || [];
    items.push({
      ico: "refresh",
      label: "重新下载",
      disabled: !srcs.length,
      title: srcs.length ? "按原来的下载地址重新下载 (" + srcs.length + " 个源)" : "没有下载来源记录, 无法重新下载",
      act: async () => {
        try {
          await App.RebuildDownload(f0.name || "", srcs, parentDir(p0), 8);
          toast("已重新加入下载队列");
          showView("dl");
          await pollTasks();
        } catch (err) { toast("重新下载失败: " + err); }
      },
    });
    items.push({ sep: true });
    items.push({ ico: "trash", label: one ? "删除" : "删除 (" + keys.length + ")", danger: true, act: () => deleteLocalFiles(keys) });
    items.push({ ico: "alert", label: "属性", act: () => showFileProps(kind, keys) });
    return items;
  }
  // 服务器层
  const s0 = libSrvEntry(keys[0]) || {};
  // 已下载过的条目 → 文案叫「重新下载」(走同一套多源任务, 但语义是重下)
  const dlLabel = s0.downloaded ? "重新下载" : "多源下载";
  items.push({
    ico: "download",
    label: one ? dlLabel : dlLabel + " (" + keys.length + ")",
    act: async () => {
      // v0.37.7: 右键路径也要在途互斥 (行内按钮有, 这里原来没有) ——
      // 创建过程中再右键同一批会重复建任务 (同 URL 双写 → 出 "x (1).zip" 副本)
      if (libDlBusy) { toast("正在创建任务, 请稍候"); return; }
      libDlBusy = true;
      let ok = 0, fail = 0, lastErr = "";
      try {
        for (const k of keys) {
          try { await App.BuildMultiSourceTask(k, saveDir, 8); ok++; }
          catch (e) { fail++; lastErr = String(e && e.message || e); }
        }
        // v0.37.7: 部分失败要说清已成功几个 —— 原来只报「创建失败」,
        // 用户不知道前几个已经建好了, 于是重跑一次 → 又多几个重复任务
        if (ok) toast("已创建 " + ok + " 个任务" + (fail ? " · " + fail + " 个失败 (" + lastErr.slice(0, 60) + ")" : ""));
        else toast("创建失败: " + friendlyErr(lastErr));
        showView("dl");
        await pollTasks();
      } finally { libDlBusy = false; }
    },
  });
  if (s0.is_dir) {
    items.push({ ico: "folder-open", label: "打开", act: () => refreshLibrary(s0.path) });
  } else if (s0.downloaded && s0.local_path) {
    items.push({ ico: "external", label: "打开", act: () => App.OpenPath(s0.local_path).catch(err => toast("打开失败: " + err)) });
  } else {
    items.push({ ico: "external", label: "打开", disabled: true, title: "尚未下载到本地" });
  }
  items.push({ sep: true });
  items.push({ ico: "trash", label: one ? "删除" : "删除 (" + keys.length + ")", danger: true, act: () => deleteServerFiles(keys) });
  return items;
}

// 文件库右键: 先按 Windows 语义选中该行, 再弹菜单。
document.addEventListener("contextmenu", (e) => {
  const tr = e.target.closest("tr[data-lib-row]");
  if (!tr) return;
  e.preventDefault();
  const kind = tr.dataset.libRow;      // "loc" | "srv"
  const key = tr.dataset.libKey;
  const selSet = kind === "loc" ? locSel : srvSel;
  if (!selSet.has(key)) {
    selSet.clear();
    selSet.add(key);
    syncSelChecks();
  }
  showCtxMenuItems(e.clientX, e.clientY, buildLibCtxMenu(kind, Array.from(selSet)), () => { updateLibBatchUI(); });
});

// 文件库行双击: 按设置打开文件 / 打开文件夹 / 无动作。
//
// 只绑 dblclick (不绑 click) —— 行上本来就没有单击动作, 所以单击勾选与
// 双击天然不打架, 不用 250ms 定时器去区分。
document.body.addEventListener("dblclick", (e) => {
  // 按钮/勾选框上的双击交给按钮自己 (改名输入框里的双击也别触发)
  if (e.target.closest("button, input, a")) return;
  const tr = e.target.closest("tr[data-lib-row]");
  if (!tr) return;
  const kind = tr.dataset.libRow, key = tr.dataset.libKey;
  if (kind === "loc") {
    if (dblClickAct === "none") return;
    const f = libLocalEntry(key);
    if (!f) return;
    const p = f.local_path || f.path;
    if (dblClickAct === "folder") {
      App.OpenDir(parentDir(p)).catch(err => toast("打开文件夹失败: " + err));
    } else {
      App.OpenPath(p).catch(err => toast("打开失败: " + err));
    }
    return;
  }
  // 服务器层: 目录 = 进入; 已下载的文件 = 打开本地副本
  const s = libSrvEntry(key);
  if (!s) return;
  if (s.is_dir) { refreshLibrary(s.path); return; }
  if (s.downloaded && s.local_path) {
    App.OpenPath(s.local_path).catch(err => toast("打开失败: " + err));
  }
});

// ---- 滑动框选 (rubber-band, v0.26.0 T7, R6) ----
//
// Windows 资源管理器的「橡皮筋选择」: 在表格空白处按下左键拖动, 画一个半透明
// 选框, 与选框相交的条目被选中, 方向任意 (从下往上滑也行)。
// Web 没有原生 API, 必须自绘 —— 三件套:
//   ① pointerdown 记起点 (排除按钮/勾选框/表头), setPointerCapture
//   ② pointermove 画 position:fixed 的选框 (视口坐标, 与行的
//      getBoundingClientRect 同一坐标系 → 滚动时自动正确)
//   ③ 每次移动对候选行求交, 交叠 = 选中
//
// container: 表格容器; rowSelector: 行选择器;
// isSelected(key) → 是否已选; setSelected(key, on) → 写回选择集。
function attachRubberBand(container, rowSelector, isSelected, setSelected) {
  if (!container || !container.addEventListener) return;
  // 行键: 文件库行 = data-lib-key; 下载任务卡 (v0.26.1) = data-open (任务 id);
  // 批量列表行 (v0.26.2) = data-bkey (条目 url)
  const keyOf = (tr) => (tr.dataset ? (tr.dataset.libKey || tr.dataset.open || tr.dataset.bkey) : "") || "";
  const rowsOf = () => Array.from(container.querySelectorAll(rowSelector));

  let curX = 0, curY = 0, startX = 0, startY = 0;
  let active = false, moved = false, baseSel = null, anchorKey = null;

  const box = document.createElement("div");
  box.className = "rubber-band";
  box.style.display = "none";
  document.body.appendChild(box);

  // applySel: 把几何选区落到行上 (Ctrl 追加 / Shift 范围 / 无修饰 = 从零选)。
  const applySel = () => {
    const l = Math.min(startX, curX), t = Math.min(startY, curY);
    const r = Math.max(startX, curX), b = Math.max(startY, curY);
    const rows = rowsOf();
    const hit = [];
    for (const tr of rows) {
      const bb = tr.getBoundingClientRect();
      if (bb.right > l && bb.left < r && bb.bottom > t && bb.top < b) hit.push(tr);
    }
    // Ctrl = 追加: 只增不减, 基线快照里的选中项一律保留
    if (baseSel) {
      for (const tr of hit) {
        const k = keyOf(tr);
        if (!isSelected(k)) setSelected(k, true);
      }
      return;
    }
    const desired = new Set();
    if (anchorKey && rows.length) {
      // Shift = 范围: 锚点行 → 命中区间 (按 DOM 序)
      const ai = rows.findIndex(tr => keyOf(tr) === anchorKey);
      const hi = hit.length ? rows.lastIndexOf(hit[hit.length - 1]) : -1;
      if (ai >= 0 && hi >= 0) {
        const lo = Math.min(ai, hi), hh = Math.max(ai, hi);
        for (let i = lo; i <= hh; i++) desired.add(keyOf(rows[i]));
      }
    } else {
      for (const tr of hit) desired.add(keyOf(tr));
    }
    for (const tr of rows) {
      const k = keyOf(tr);
      const want = desired.has(k);
      if (!!isSelected(k) !== want) setSelected(k, want);
    }
  };

  container.addEventListener("pointerdown", (e) => {
    if (e.button !== 0) return;                                 // 只左键
    if (e.target.closest("button, input, a, label, thead")) return; // 按钮/勾选框/表头不启动
    const tr = e.target.closest(rowSelector);
    startX = curX = e.clientX; startY = curY = e.clientY;
    active = true; moved = false;
    const rows = rowsOf();
    // Ctrl = 追加 (基线快照); Shift = 从锚点行起算范围
    baseSel = (e.ctrlKey || e.metaKey) ? new Set(rows.map(keyOf).filter(k => isSelected(k))) : null;
    anchorKey = null;
    if (e.shiftKey) {
      for (let i = rows.length - 1; i >= 0; i--) {
        if (isSelected(keyOf(rows[i]))) { anchorKey = keyOf(rows[i]); break; }
      }
      if (!anchorKey && tr) anchorKey = keyOf(tr);
    }
    // setPointerCapture / preventDefault 挪到 pointermove 确认拖拽之后:
    // 此处就捕获会把后续 click 重定向到容器, 下载任务卡的"点击打开详情"
    // 会失效 (文件库行没有点击动作所以一直没暴露) —— 纯点击路径必须零打扰
  });

  container.addEventListener("pointermove", (e) => {
    if (!active) return;
    curX = e.clientX; curY = e.clientY;
    if (!moved && (Math.abs(curX - startX) > 3 || Math.abs(curY - startY) > 3)) {
      moved = true;
      // 确认真拖拽 → 接管后续指针事件 (拖出容器也不丢), 并禁掉文字选中
      try { container.setPointerCapture(e.pointerId); } catch (err) { /* 老 WebView 不支持就算了 */ }
      e.preventDefault();
    }
    if (!moved) return;
    box.style.display = "block";
    box.style.left = Math.min(startX, curX) + "px";
    box.style.top = Math.min(startY, curY) + "px";
    box.style.width = Math.abs(curX - startX) + "px";
    box.style.height = Math.abs(curY - startY) + "px";
    applySel();
  });

  const finish = (e) => {
    if (!active) return;
    active = false;
    box.style.display = "none";
    try { container.releasePointerCapture(e.pointerId); } catch (err) {}
    if (!moved) return;   // 移动 <3px = 普通点击, 不动选择集
    applySel();           // 最后一帧: 以松手位置定稿
  };
  container.addEventListener("pointerup", finish);
  container.addEventListener("pointercancel", finish);
}

// libSelWriter: 选择集写回 (框选/全选共用) —— 改集合 + 同步勾选框 + 刷新计数。
function libSelWriter(kind) {
  const set = kind === "loc" ? locSel : srvSel;
  const cls = kind === "loc" ? ".loc-chk" : ".srv-chk";
  return (key, on) => {
    if (on) set.add(key); else set.delete(key);
    // 直接按 key 找那一个勾选框 —— 框选时每帧会写很多行, 扫全表是 O(n²)
    let box = null;
    try {
      const esc = (typeof CSS !== "undefined" && CSS.escape) ? CSS.escape(key) : key.replace(/["\\]/g, "\\$&");
      box = document.querySelector(cls + '[data-path="' + esc + '"]');
    } catch (e) { box = null; }
    if (!box) box = Array.from(document.querySelectorAll(cls)).find(c => c.dataset.path === key);
    if (box) box.checked = on;
    updateLibBatchUI();
  };
}

// libFocusLayer: 最近交互过的层 (Ctrl+A 全选哪一层)。
let libFocusLayer = "loc";
function markLibLayer(kind) { libFocusLayer = kind; }

// 两层各挂一个框选
attachRubberBand($("#lib-local-tbl"), "tr[data-lib-key]",
  (k) => locSel.has(k), libSelWriter("loc"));
attachRubberBand($("#lib-srv-tbl"), "tr[data-lib-key]",
  (k) => srvSel.has(k), libSelWriter("srv"));
// 下载任务列表也挂一个 (v0.26.1) — 选择集就是 selectedIds, 与勾选框/Ctrl+点击同源
attachRubberBand($("#dl-list"), ".drow",
  (k) => selectedIds.has(k),
  (k, on) => {
    if (on) { selectedIds.add(k); selAnchor = k; } else selectedIds.delete(k);
    applyTaskSelection();
  });
// 批量导入列表也挂一个 (v0.26.2) — 写回 batchItems[].checked 并同步行勾选框/计数
attachRubberBand($("#batch-list"), ".brow",
  (k) => { const it = batchItems.find(x => x.url === k); return !!(it && it.checked); },
  (k, on) => {
    const it = batchItems.find(x => x.url === k);
    if (!it || it.checked === on) return;
    it.checked = on;
    const cb = document.querySelector('#batch-list input[data-burl="' + (typeof CSS !== "undefined" && CSS.escape ? CSS.escape(k) : k.replace(/["\\]/g, "\\$&")) + '"]');
    if (cb) cb.checked = on;
    const row = cb && cb.closest(".brow");
    if (row) row.classList.toggle("sel", on);
    const picked = batchItems.filter(x => x.checked).length;
    $("#batch-picked").textContent = `已选 ${picked}/${batchItems.length}`;
  });

// Ctrl+A: 全选当前层 (输入框聚焦时让位给输入框自己的全选)。
document.addEventListener("keydown", (e) => {
  if (!(e.ctrlKey || e.metaKey) || String(e.key).toLowerCase() !== "a") return;
  const t = e.target;
  if (t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.isContentEditable)) return;
  // 下载页: 全选当前可见任务 (尊重筛选/搜索)
  if (curView === "dl") {
    e.preventDefault();
    selectedIds.clear();
    visibleTasks().forEach(x => selectedIds.add(x.id));
    selAnchor = null;
    applyTaskSelection();
    return;
  }
  // 批量整页: Ctrl+A = 全选 (与「全选」按钮同语义)
  if (curView === "batch") {
    e.preventDefault();
    batchItems.forEach(it => it.checked = true);
    renderBatchList();
    return;
  }
  if (curView !== "lib") return;
  const body = libFocusLayer === "loc" ? $("#lib-local-body") : $("#lib-body");
  if (!body || !body.querySelectorAll) return;
  const rows = body.querySelectorAll("tr[data-lib-key]");
  if (!rows.length) return;
  e.preventDefault();
  const set = libFocusLayer === "loc" ? locSel : srvSel;
  set.clear();
  rows.forEach(tr => set.add(tr.dataset.libKey));
  syncSelChecks();
});

// 交互某层 → 记住是哪一层 (Ctrl+A / Shift 锚点用)
document.addEventListener("pointerdown", (e) => {
  const tr = e.target.closest("tr[data-lib-row]");
  if (tr) markLibLayer(tr.dataset.libRow);
}, true);
document.body.addEventListener("change", (e) => {
  if (e.target.classList && e.target.classList.contains("loc-chk")) markLibLayer("loc");
  if (e.target.classList && e.target.classList.contains("srv-chk")) markLibLayer("srv");
});

// renderCrumbs: 目录面包屑 (下载根 / 子目录逐级)。
function renderCrumbs(p) {
  const box = $("#lib-crumbs");
  if (!box) return;
  box.hidden = !p; // 下载根时面包屑是废话 → 整条隐藏 (v0.15.0)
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

// ---- 文件库批量勾选 + 删除 (两组独立, v0.14.6) ----
// 确认弹窗 (服务器删除用): 提示连同集群所有节点一并删除。
// warnText: 底部警告行文案 (可选; 默认 = 文件删除语义, 任务删除传自己的)。
let delCb = null;
// askDeleteConfirm: 通用删除确认框。
// v0.28.2: withFileChk=true 时显示"同时删除磁盘上的文件"勾选, 用户点确认
// 时把勾选状态作为 cb 第一个参数传入 —— 删不删文件由用户当场决定。
// v0.35.1: 勾选框的默认状态按"这次要删的东西"决定 (opt.defaultFileChk):
//   · 全是**已完成**的任务 → 默认不勾 (成品有价值, 家规保文件)
//   · 含未完成任务 → 默认勾上 (IDM 同款: 取消任务 = 连半截文件一起清)
// 危险默认改成按语义决定, 而不是一律勾上。
function askDeleteConfirm(msg, cb, warnText, withFileChk, opt) {
  $("#del-msg").textContent = msg;
  $("#del-warn").textContent = warnText || "⚠ 此操作不可恢复 — 删除的是文件本体，不只是列表记录";
  const row = $("#del-file-row");
  if (row) {
    row.hidden = !withFileChk;
    if (withFileChk) {
      const def = !opt || opt.defaultFileChk === undefined ? true : !!opt.defaultFileChk;
      $("#del-file-chk").checked = def;
      const note = $("#del-file-note");
      if (note) {
        note.textContent = def ? "" : "已完成的下载只删列表记录, 成品文件保留";
        note.hidden = def;
      }
    }
  }
  delCb = cb;
  $("#del-dlg").hidden = false;
}
$("#del-cancel").addEventListener("click", () => { $("#del-dlg").hidden = true; delCb = null; });
$("#del-ok").addEventListener("click", () => {
  $("#del-dlg").hidden = true;
  const cb = delCb;
  const delFile = $("#del-file-chk") ? $("#del-file-chk").checked : false;
  delCb = null;
  if (cb) cb(delFile);
});

// 勾选: 行复选框 / 全选框 (委托 change 事件)
document.body.addEventListener("change", (e) => {
  const t = e.target;
  // v0.34.0: 详情页队列下拉 (事件委托, 不随 600ms 重绘销毁)
  if (t.id === "dt-queue") {
    const id = t.dataset.dtid;
    if (id) App.SetTaskQueue(id, t.value).then(() => toast("已移到队列 " + t.value)).catch(err => toast("失败: " + friendlyErr(err)));
    return;
  }
  // 下载任务卡勾选框 (v0.26.1): 与卡片点击/框选共用 selectedIds
  if (t.classList && t.classList.contains("dl-chk")) {
    if (t.checked) { selectedIds.add(t.dataset.id); selAnchor = t.dataset.id; }
    else selectedIds.delete(t.dataset.id);
    applyTaskSelection();
    return;
  }
  if (t.classList && t.classList.contains("loc-chk")) {
    if (t.checked) locSel.add(t.dataset.path); else locSel.delete(t.dataset.path);
    updateLibBatchUI();
    return;
  }
  if (t.classList && t.classList.contains("srv-chk")) {
    if (t.checked) srvSel.add(t.dataset.path); else srvSel.delete(t.dataset.path);
    updateLibBatchUI();
    return;
  }
  if (t.id === "loc-selall") {
    document.querySelectorAll(".loc-chk").forEach(c => {
      if (t.checked) locSel.add(c.dataset.path); else locSel.delete(c.dataset.path);
      c.checked = t.checked;
    });
    updateLibBatchUI();
    return;
  }
  if (t.id === "srv-selall") {
    document.querySelectorAll(".srv-chk").forEach(c => {
      if (t.checked) srvSel.add(c.dataset.path); else srvSel.delete(c.dataset.path);
      c.checked = t.checked;
    });
    updateLibBatchUI();
    return;
  }
  // 下载页全选 (v0.26.1): 只选当前可见的任务 (尊重筛选/搜索 ——
  // 配合"完成"筛选 = 一键清已完成; "全部"筛选 = 全部删除)
  if (t.id === "dl-selall") {
    selectedIds.clear();
    if (t.checked) visibleTasks().forEach(x => selectedIds.add(x.id));
    selAnchor = null;
    applyTaskSelection();
    return;
  }
});

// 下载页批量删除所选: 统一确认框 + "同时删除文件"勾选 (v0.28.2 ——
// 删不删文件由用户勾选决定, 不再按任务状态硬编码)
$("#dl-delbatch").addEventListener("click", () => {
  if (!selectedIds.size) return;
  const ids = Array.from(selectedIds);
  askDeleteConfirm(
    `将移除所选的 ${ids.length} 个任务。勾选「同时删除磁盘上的文件」时文件一并删除；不勾选则只移除任务记录，文件保留。`,
    (delFile) => {
      // v0.34.0: 等结果再报 —— 旧版先 toast 成功后发 Promise (未 await),
      // 文件被占用删除失败 (引擎 v0.30.1 特意把错误带回来) 又被吞掉,
      // 用户以为已删, 半截文件留在盘上。
      selectedIds.clear();
      selAnchor = null;
      applyTaskSelection();
      Promise.allSettled(ids.map(id => App.RemoveTask(id, delFile))).then(rs => {
        const fails = rs.filter(r => r.status === "rejected").map(r => String(r.reason));
        pollTasks();
        if (fails.length) {
          toast(`已移除 ${ids.length - fails.length} 个任务 · ${fails.length} 个文件删除失败: ${fails[0].slice(0, 60)}`);
        } else {
          toast(delFile ? `已删除 ${ids.length} 个任务及文件` : `已移除 ${ids.length} 个任务记录 (文件保留)`);
        }
      });
    },
    "⚠ 此操作不可恢复 — 移除后任务的下载进度/断点将丢失",
    true);
});

// 本地批量删除: 确认框 (v0.35.1; v0.36.0 收敛到 deleteLocalFiles)
$("#loc-delbatch").addEventListener("click", () => {
  if (!locSel.size) return;
  deleteLocalFiles(Array.from(locSel));
});

// 服务器批量删除: 弹窗确认 (连同集群所有节点; v0.36.0 收敛)
$("#srv-delbatch").addEventListener("click", () => {
  if (!srvSel.size) return;
  deleteServerFiles(Array.from(srvSel));
});

let libDlBusy = false; // v0.34.0: 文件库多源下载双击互斥
document.body.addEventListener("click", async (e) => {
  const open = e.target.closest("[data-lib-open]");
  if (open) {
    refreshLibrary(open.dataset.libOpen);
    return;
  }
  const dl = e.target.closest("[data-lib-dl]");
  if (dl) {
    // v0.34.0: 在途互斥 (同 #dlg-ok) —— 双击重复建任务
    if (libDlBusy) return;
    libDlBusy = true;
    try {
      await App.BuildMultiSourceTask(dl.dataset.libDl, saveDir, 8);
      toast("任务已创建 · 多源并发下载");
      showView("dl");
      await pollTasks();
    } catch (err) { toast("创建失败: " + friendlyErr(err)); } finally { libDlBusy = false; }
    return;
  }
  // 已下载文件: 打开文件 (v0.13.1); 失败任务: 重新下载 (v0.13.2, 断点续传恢复)
  const openfile = e.target.closest("[data-lib-openfile]");
  if (openfile) {
    App.OpenPath(openfile.dataset.libLocal).then(() => toast("已打开文件")).catch(err => toast("打开失败: " + err));
    return;
  }
  // 打开所在文件夹 (v0.26.0 T2, R1)
  const opendir = e.target.closest("[data-lib-opendir]");
  if (opendir) {
    App.OpenDir(opendir.dataset.libOpendir).then(() => toast("已打开文件夹")).catch(err => toast("打开文件夹失败: " + err));
    return;
  }
  // v0.35.1: 行内重命名按钮 (原来只有右键菜单里有, 几乎发现不了)
  const ren = e.target.closest("[data-lib-rename]");
  if (ren) {
    const tr = ren.closest("tr[data-lib-row]");
    if (tr) startInlineRename(tr, ren.dataset.libRename, ren.dataset.libName || "");
    return;
  }
  const retry = e.target.closest("[data-lib-retry]");
  if (retry) {
    // v0.37.7: 不要无条件报「已恢复下载」—— 后端对不存在的任务 id 是静默 return,
    // 界面弹了成功提示但下载永远不会开始, 用户一直干等
    App.ResumeTask(retry.dataset.libRetry)
      .then(() => { toast("已恢复下载"); setTimeout(pollTasks, 300); })
      .catch((err) => toast("恢复失败: " + friendlyErr(err)));
    return;
  }
  // 删除 (本地/服务器: 均弹确认框 —— 家规「破坏性操作一律确认」;
  // v0.36.0: 行内/右键/批量统一收敛到 deleteLocalFiles/deleteServerFiles)
  const delfile = e.target.closest("[data-lib-delfile]");
  if (delfile) {
    deleteLocalFiles([delfile.dataset.libDelfile]);
    return;
  }
  const delsrv = e.target.closest("[data-lib-delsrv]");
  if (delsrv) {
    deleteServerFiles([delsrv.dataset.libDelsrv]);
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
    return health.map(h => ({ label: h.label, host: "", blocked: false, bytes: h.bytes, segs: h.segs, speed: h.speed, fails: h.fails || 0, down: !!h.down }));
  }
  const rows = per.map(p => {
    const h = health.find(x => x.label === p.label);
    return { label: p.label, host: p.host || "", blocked: !!p.blocked, bytes: p.bytes, segs: p.segs, speed: h ? h.speed : undefined, fails: h ? (h.fails || 0) : 0, down: h ? !!h.down : false, discovered: !h };
  });
  for (const h of health) {
    if (!rows.some(x => x.label === h.label)) {
      rows.push({ label: h.label, host: "", blocked: false, bytes: 0, segs: 0, speed: h.speed, fails: h.fails || 0, down: !!h.down, discovered: false });
    }
  }
  return rows;
}
// 剩余秒数: 下载中、还有未完成字节、且速度不至于显示成 0.0 MB/s 时才算, 否则返回 0
// (列表卡不显示, 详情概览显示 "--")。起步瞬间 speed 可能是 2e-10 这种"大于 0"的
// 极小值, 旧判断只看 speed > 0 → 相除得到「剩余 218181879682 分 51 秒」。
// taskRow 与详情概览共用, 两处口径一致。
const ETA_MIN_SPEED = 0.05; // MB/s: 再低 toFixed(1) 就显示 0.0 MB/s
function etaSecOf(d) {
  return (d.status === "down" && d.speed >= ETA_MIN_SPEED && d.size > d.done)
    ? (d.size - d.done) / (d.speed * MB) : 0;
}
function taskRow(d) {
  const pct = d.size > 0 ? Math.min(100, (d.done / d.size) * 100) : 0; // v0.34.0: 服务器虚报 CL 时钳 100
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
  // IDM 式信息行 (v0.13.1): 已下载/总量 · 百分比 · 实时速度 · 剩余 · 已用
  const etaSec = etaSecOf(d);
  const etaTxt = etaSec > 0 ? "剩余 " + fmtEta(etaSec) : "";
  const usedTxt = (d.status === "down" && d.elapsed_sec > 0) ? "已用 " + fmtEta(d.elapsed_sec) : "";
  const stat = d.status === "probing"
    ? `探测中 · 获取文件信息…`
    : d.status === "down"
    ? `${fmtSize(d.done)} / ${fmtSize(d.size)} · ${pct.toFixed(1)}% · ${d.speed.toFixed(1)} MB/s` +
      (etaTxt ? ` · ${etaTxt}` : "") + (usedTxt ? ` · ${usedTxt}` : "")
    : d.status === "paused" ? `已暂停 · ${fmtSize(d.done)} / ${fmtSize(d.size)} · ${pct.toFixed(1)}%`
    : d.status === "error" ? `${STATUS_LABEL.error} · ${fmtSize(d.done)} / ${fmtSize(d.size)} · ${pct.toFixed(1)}%`
    : d.status === "queued" ? `排队中 · 第 ${d.queue_pos || "?"} 位`
    : d.status === "scheduled" ? `定时 ${d.start_at || ""} 开始 · ${fmtSize(d.size)} (点 ▶ 立即开始)`
    : doneMark(d);
  const orderBtns = d.status === "queued"
    ? `<button class="ibtn" data-act="up" data-id="${d.id}" title="上移 (提前开始下载)">${ico("up")}</button>
       <button class="ibtn" data-act="down" data-id="${d.id}" title="下移">${ico("down")}</button>`
    : "";
  const btns = d.status === "probing"
    ? "" // 探测中: 定型后自动开始, 不给继续/暂停 (点了也是空转)
    : d.status === "down"
    ? `<button class="ibtn" data-act="pause" data-id="${d.id}" title="暂停">${ico("pause")}</button>`
    : d.status === "done"
      ? `<button class="ibtn" data-act="openfile" data-path="${esc(d.path)}" title="打开文件">${ico("folder-open")}</button>`
      : d.status === "error"
        ? `<button class="ibtn" data-act="resume" data-id="${d.id}" title="重新下载 (断点续传恢复)">${ico("refresh")}</button>`
        : `<button class="ibtn" data-act="resume" data-id="${d.id}" title="继续">${ico("play")}</button>`;
  const retryTxt = d.retry_in > 0
    ? ` · <span style="color:var(--warn)">${d.retry_in >= 90 ? Math.round(d.retry_in / 60) + " 分钟" : d.retry_in + " 秒"}后自动重试</span>`
    : "";
  // v0.35.1: 错误行不再写"点继续重试"这种指向不明的文字 (行内已有 ↻ 重新
  // 下载按钮, 用户点文字却点不动) → 明确指向按钮。
  const errLine = d.status === "error"
    ? `<div class="contrib" style="color:var(--danger)">${esc(d.error || "")}${retryTxt} · 点右侧 ↻ 立即重试</div>`
    : "";
  const contrib = stats.length
    ? stats.map((p, i) => `<span><span class="sw ${srcColor(i)}"></span>${esc(p.label)} <b>${fmtSize(p.bytes)}</b> · ${p.segs} 段</span>`).join("") +
      (d.status === "down" ? `<span>${d.conns} 连接 · 平均 ${(d.avg_speed || d.speed).toFixed(1)} MB/s</span>` : "")
    : `<span>${(d.sources || []).length || 1} 源 · ${d.status === "down" ? d.conns + " 连接 · 平均 " + (d.avg_speed || d.speed).toFixed(1) + " MB/s" : ""}</span>`;
  return `<div class="card drow" data-open="${d.id}">
    <div class="top"><input type="checkbox" class="dl-chk" data-id="${d.id}"${selectedIds.has(d.id) ? " checked" : ""} title="选中此任务 (可框选/全选后批量删除)"><span class="proto">${esc(d.proto)}</span>
    <span class="fname" title="${esc(d.name)}">${esc(d.name)}</span>
    <span class="size">${stat}</span>
    <div class="rowbtns">${orderBtns}${btns}<button class="ibtn" data-act="remove" data-id="${d.id}" title="移除">${ico("x")}</button></div></div>
    <div class="bar">${bar}</div>
    <div class="contrib">${contrib}<span style="margin-left:auto;color:var(--brand)">详情 ›</span></div>${errLine}</div>`;
}

// showToastDialog v0.25.0: 通用信息对话框 (ZIP 预览等)。
function showToastDialog(title, html) {
  const el = $("#zip-dlg");
  if (!el) { toast(title); return; }
  $("#zip-dlg-title").textContent = title;
  $("#zip-dlg-body").innerHTML = html;
  el.hidden = false;
}

// doneMark: 完成态标签 (附 SHA-256 校验徽标 — IDM 式的"下完就验")。
function doneMark(d) {
  let s = STATUS_LABEL.done;
  if (d.hashing) s += " · 校验中…";
  else if (d.verify === "ok") s += " · ✓ 已校验";
  else if (d.verify === "mismatch") s += " · ⚠ 校验不符";
  return s;
}

// ---- 多选 (Ctrl/Shift+点击) 与右键菜单 (v0.12) ----
const selectedIds = new Set();
let selAnchor = null; // Shift 范围选择的锚点

// applyTaskSelection: 选中态的唯一同步点 —— 卡片高亮 + 勾选框 + 批量按钮。
// (renderList 每 600ms 重建 DOM, 所以 taskRow 模板里也回显 checked;
//  勾选框/框选/全选改的都只是 selectedIds, 落地全走这里。)
function applyTaskSelection() {
  $$("#dl-list .drow").forEach(el => el.classList.toggle("sel", selectedIds.has(el.dataset.open)));
  $$("#dl-list .dl-chk").forEach(c => { c.checked = selectedIds.has(c.dataset.id); });
  updateDlBatchUI();
}
function clearTaskSelection() { selectedIds.clear(); selAnchor = null; applyTaskSelection(); }

// updateDlBatchUI: 下载页「全选/删除所选」状态 (仿文件库 updateLibBatchUI)。
function updateDlBatchUI() {
  const btn = $("#dl-delbatch"), sa = $("#dl-selall");
  if (btn) {
    btn.disabled = selectedIds.size === 0;
    btn.textContent = "删除所选" + (selectedIds.size ? " (" + selectedIds.size + ")" : "");
  }
  if (sa) {
    const n = visibleTasks().length;
    sa.checked = n > 0 && selectedIds.size >= n;
    sa.indeterminate = selectedIds.size > 0 && selectedIds.size < n;
  }
}

function hideCtxMenu() { const m = $("#ctx-menu"); if (m) m.hidden = true; }
document.addEventListener("click", (e) => { if (!e.target.closest("#ctx-menu")) hideCtxMenu(); });
// v0.35.0: 对话框栈 —— Esc 关**最后打开**的那个 (显式栈, 不再按 DOM 序
// 猜: del-dlg 在 DOM 里恒排在 confirm-dlg 之后, 旧版两个框叠着时 Esc 先关
// 错的那个)。栈由 MutationObserver 维护 (监听 .overlay 的 hidden 属性)。
const DLG_IDS = ["confirm-dlg", "del-dlg", "new-dlg", "prop-dlg", "sched-dlg", "zip-dlg", "close-dlg"];
// 每个对话框关闭时要清的上下文 (旧版只在各自的取消按钮里清, Esc 关闭漏清 →
// 下次打开是死框)。
const DLG_CLEANUP = {
  "confirm-dlg": () => { confirmCtx = null; },
  "del-dlg": () => { delCb = null; },
};
let dlgStack = [];
function syncDlgStack() {
  const open = [];
  for (const id of DLG_IDS) {
    const d = document.getElementById(id);
    if (d && !d.hidden) open.push(id);
  }
  // 栈序 = 打开顺序 (MutationObserver 记的 seq), DOM 序仅作兜底
  dlgStack = open.slice().sort((a, b) => (dlgSeq[a] || 0) - (dlgSeq[b] || 0));
}
const dlgSeq = {};
let dlgSeqN = 0;
function closeTopDialog() {
  syncDlgStack();
  const top = dlgStack[dlgStack.length - 1];
  if (!top) return false;
  const d = document.getElementById(top);
  if (d) d.hidden = true;
  const cl = DLG_CLEANUP[top];
  if (cl) cl();
  return true;
}
if (typeof MutationObserver !== "undefined") {
  const mo = new MutationObserver((muts) => {
    for (const mu of muts) {
      const el = mu.target;
      if (!el || !el.classList || !el.classList.contains("overlay")) continue;
      const id = el.id;
      if (!id) continue;
      if (!el.hidden) {
        if (!dlgSeq[id]) dlgSeq[id] = ++dlgSeqN; // 首次打开记序
      } else {
        delete dlgSeq[id]; // 关闭后下次重开 = 新的一层
      }
    }
  });
  mo.observe(document.body, { attributes: true, attributeFilter: ["hidden"], subtree: true });
}
document.addEventListener("keydown", (e) => {
  if (e.key === "Escape") {
    hideCtxMenu();
    // v0.35.0: 关栈顶对话框 (显式栈), 没有对话框才切整页
    if (closeTopDialog()) return;
    if (curView === "batch") { clearTimeout(batchAutoTimer); batchAutoTimer = null; showView("dl"); } // 批量整页: Esc = 返回下载页 (v0.35.5: 与 batch-back 对齐, 自动解析定时器不跨视图)
    return;
  }
  // v0.36.0: 键盘操作选中任务 (输入控件聚焦/对话框打开时不劫持按键)
  const ae = document.activeElement;
  const typing = ae && /^(INPUT|TEXTAREA|SELECT)$/.test(ae.tagName || "");
  if (typing || curView !== "dl" || selectedIds.size === 0 || (typeof dlgStack !== "undefined" && dlgStack.length)) return;
  if (e.key === "Delete") {
    // 与「删除所选」同一条确认路径 (勾选决定删不删文件)
    const btn = $("#dl-delbatch");
    if (btn && !btn.disabled) { e.preventDefault(); btn.click(); }
  } else if (e.key === " ") {
    // Space: 选中里有下载中 → 暂停; 否则 → 继续
    e.preventDefault();
    const sel = [...selectedIds].map(id => tasks.find(t => t.id === id)).filter(Boolean);
    const anyDown = sel.some(t => t.status === "down");
    sel.forEach(t => {
      if (anyDown && t.status === "down") App.PauseTask(t.id);
      else if (!anyDown && (t.status === "paused" || t.status === "error")) App.ResumeTask(t.id);
    });
    // v0.37.7: 只报实际会动的那些 —— 原来无条件说「已暂停」, 但任务 id 失效时
    // 后端静默 return, 用户以为暂停了其实没动
    const willAct = sel.filter(t => anyDown ? t.status === "down" : (t.status === "paused" || t.status === "error"));
    if (!willAct.length) { toast("选中的任务没有可暂停/继续的"); return; }
    toast((anyDown ? "已暂停 " : "已继续 ") + willAct.length + " 个任务");
  }
});
if (typeof window.addEventListener === "function") window.addEventListener("blur", hideCtxMenu);

// 多选过滤后的可见列表 (Shift 范围选择按可见顺序)
function visibleTasks() {
  return tasks.filter(t => {
    if (dlFilter !== "all" && t.status !== dlFilter) return false;
    if (dlQuery && !(t.name || "").toLowerCase().includes(dlQuery)) return false;
    return true;
  });
}

function buildCtxMenu(sel) {
  const items = [];
  const sts = sel.map(id => tasks.find(t => t.id === id)).filter(Boolean);
  const hasDown = sts.some(t => t.status === "down");
  const hasPausable = sts.some(t => t.status === "paused" || t.status === "error");
  const first = sts[0];
  if (hasDown) items.push({ ico: "pause", label: "暂停", act: () => sts.forEach(t => t.status === "down" && App.PauseTask(t.id)) });
  if (hasPausable) items.push({ ico: "play", label: "继续", act: () => sts.forEach(t => (t.status === "paused" || t.status === "error") && App.ResumeTask(t.id)) });
  if (first) {
    const dir = (first.path || "").replace(/[\\/][^\\/]*$/, "");
    items.push({ ico: "folder-open", label: "打开所在目录", act: () => App.OpenDir(dir).catch(err => toast("打开目录失败: " + err)) });
    const urls = (first.source_urls || []).filter(Boolean);
    if (urls.length) items.push({ ico: "link", label: urls.length > 1 ? `复制链接 (${urls.length})` : "复制下载链接", act: () => copyText(urls.join("\n")) });
    if (first.sha256) items.push({ ico: "copy", label: "复制 SHA-256", act: () => copyText(first.sha256) });
  }
  items.push({ sep: true });
  items.push({ ico: "trash", label: sel.length > 1 ? `移除 (${sel.length})` : "移除任务", danger: true, act: () => {
    // v0.28.2: 统一确认框 + "同时删除文件"勾选 (作用于所选全部任务)
    // v0.35.1: 勾选框默认值按所选任务构成决定 —— 全是已完成的 → 默认不勾
    // (成品有价值, 删记录即可); 含未完成的 → 默认勾 (IDM 同款)。
    const allDone = sts.length > 0 && sts.every(t => t.status === "done");
    askDeleteConfirm(
      `将移除所选的 ${sel.length} 个任务。`,
      (delFile) => {
        // v0.35.5: 等结果再报 (对齐 #dl-delbatch 批量路径) —— 旧版先 toast
        // 成功后发 Promise (未 await), 文件被占用删除失败被吞, 半截文件留在盘上。
        Promise.allSettled(sel.map(t => App.RemoveTask(t.id, delFile))).then(rs => {
          const fails = rs.filter(r => r.status === "rejected").map(r => String(r.reason));
          pollTasks();
          if (fails.length) {
            toast(`已移除 ${sel.length - fails.length} 个任务 · ${fails.length} 个文件删除失败: ${fails[0].slice(0, 60)}`);
          } else {
            toast(delFile ? `已删除 ${sel.length} 个任务及文件` : `已移除 ${sel.length} 个任务记录 (文件保留)`);
          }
        });
      },
      "⚠ 此操作不可恢复 — 移除后任务的下载进度/断点将丢失",
      true,
      { defaultFileChk: !allDone });
  } });
  return items;
}

// showCtxMenuItems: 渲染并定位一个右键菜单 (items: {ico,label,act,danger,disabled,title,sep})。
// after: 菜单项执行后的收尾回调 (默认刷新任务列表)。
function showCtxMenuItems(x, y, items, after) {
  const m = $("#ctx-menu");
  m.innerHTML = items.map((it, i) => it.sep
    ? '<div class="ctx-sep"></div>'
    : `<button class="ctx-item${it.danger ? " danger" : ""}" data-i="${i}"${it.disabled ? " disabled" : ""}${it.title ? ` title="${esc(it.title)}"` : ""}>${ico(it.ico)}${esc(it.label)}</button>`).join("");
  m.querySelectorAll(".ctx-item").forEach(btn => btn.addEventListener("click", () => {
    const it = items[+btn.dataset.i];
    hideCtxMenu();
    if (it && it.act && !it.disabled) { it.act(); (after || pollTasks)(); }
  }));
  m.hidden = false;
  // 贴边: 别溢出视口
  const r = m.getBoundingClientRect();
  m.style.left = Math.min(x, window.innerWidth - r.width - 8) + "px";
  m.style.top = Math.min(y, window.innerHeight - r.height - 8) + "px";
}

function showCtxMenu(x, y, sel) {
  if (!sel.length) return;
  showCtxMenuItems(x, y, buildCtxMenu(sel), pollTasks);
}

// 空态插图 (线稿: 下载箭头入托盘 + 氛围点)
const EMPTY_ART = '<svg class="emptyart" viewBox="0 0 130 100" fill="none" stroke="var(--muted)" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">' +
  '<rect x="32" y="64" width="66" height="13" rx="6.5" opacity=".55"/>' +
  '<path d="M65 14v34" opacity=".85"/><path d="m51 34 14 14 14-14" opacity=".85"/>' +
  '<circle cx="106" cy="22" r="4" opacity=".3"/><circle cx="20" cy="32" r="6" opacity=".25"/><circle cx="100" cy="48" r="3" opacity=".4"/></svg>';

// v0.35.1: 恢复引导的 dismissed 标记 (用户点"稍后"后不再出现)
let resumeHintDismissed = false;
function renderList() {
  const el = $("#dl-list");
  let shown = visibleTasks();
  // v0.36.0: 列表排序 (筛选后应用, 默认保持引擎列表顺序)
  if (dlSort && DL_SORTERS[dlSort]) shown = [...shown].sort(DL_SORTERS[dlSort]);
  // v0.36.0: 筛选 chips 计数徽章 + 一键按钮显隐
  {
    const counts = { all: tasks.length, down: 0, queued: 0, paused: 0, done: 0, error: 0 };
    tasks.forEach(t => { if (counts[t.status] !== undefined) counts[t.status]++; });
    $$("#dl-filters .fpill").forEach(b => {
      const c = $("#fc-" + b.dataset.f);
      if (c) c.textContent = counts[b.dataset.f] !== undefined ? counts[b.dataset.f] : 0;
    });
    const rf = $("#dl-retry-failed"), cd = $("#dl-clear-done");
    if (rf) rf.hidden = counts.error === 0;
    if (cd) cd.hidden = counts.done === 0;
  }
  // v0.35.1: 重启后未完成任务的一键恢复引导 —— 只在"本次启动有恢复出来的
  // 暂停任务"时出现 (恢复后一直挂着提示条反而是噪音)。
  const hint = $("#dl-resume-hint");
  if (hint) {
    const resumable = tasks.filter(t => t.status === "paused" && t.done > 0);
    const show = !resumeHintDismissed && tasks.length > 0 && resumable.length > 0 &&
      tasks.every(t => t.status === "paused" || t.status === "done");
    hint.style.display = show ? "flex" : "none";
    if (show) {
      const c = $("#dl-resume-count");
      if (c) c.textContent = String(resumable.length);
    }
  }
  // v0.30.1: 勾选集按可见集剪枝 —— 「全部」下勾 5 个 → 切「完成」筛选 →
  // 旧逻辑「删除所选」会把看不见的任务连文件一起删掉 (数据事故级)
  for (const id of Array.from(selectedIds)) {
    if (!shown.some(x => x.id === id)) selectedIds.delete(id);
  }
  if (!tasks.length) {
    // v0.37.11: emptystate class 让气泡自适应填满剩余高度 (原来只有内容高,
    // 下面一大片空白, 看着像界面没加载完)
    el.innerHTML = '<div class="card emptystate"><div class="emptywrap">' + EMPTY_ART +
      '<div class="emptytitle">还没有下载任务</div><div class="emptyhint">' +
      (session.mode === "cluster" ? "从左侧文件库点「多源下载」, 或点右上「新建任务」粘贴直链" : "点右上「新建任务」粘贴直链, 也可直接复制链接让剪贴板帮你填") +
      '</div></div></div>';
  } else if (!shown.length) {
    el.innerHTML = '<div class="card empty">没有符合筛选条件的任务</div>';
  } else {
    // v0.36.0: keyed 差分渲染 —— 旧版每 600ms 全量 innerHTML 重建 (选中态/
    // hover/滚动位置靠回写维持, 交互脆弱); 现按任务 id 复用 DOM 节点:
    // 内容未变的卡完全不动 (保留交互态), 变了的重建, 顺序用 appendChild
    // 重排 (逐个 append 到末尾 = 目标顺序, 已在原位的 append 是 no-op 移动)。
    // 回归修复 (v0.36.0 起): 变了的卡换新前必须先摘掉旧节点 —— 旧版只覆盖
    // 局部变量 node, 旧卡仍挂在列表里, 且已从 byKey 删除 → 兜底清理也扫不到;
    // 于是下载中的任务每轮轮询都在列表尾部多留一张上一轮的快照卡
    // (600ms 一张, 2 分钟 ≈ 200+ 张, 筛选计数却仍是「全部 1」)。
    const htmls = shown.map(taskRow);
    const byKey = new Map();
    for (const c of [...el.children]) {
      if (c.dataset && c.dataset.open) byKey.set(c.dataset.open, c);
      else el.removeChild(c); // 空态残留等非卡片节点清掉
    }
    for (let i = 0; i < shown.length; i++) {
      let node = byKey.get(shown[i].id);
      byKey.delete(shown[i].id);
      if (!node || node.__tpl !== htmls[i]) {
        const wrap = document.createElement("div");
        wrap.innerHTML = htmls[i];
        const fresh = wrap.firstElementChild || wrap;
        if (node) el.removeChild(node); // 内容变了: 换新卡前先摘旧卡
        node = fresh;
        node.__tpl = htmls[i];
      }
      el.appendChild(node);
    }
    for (const stale of byKey.values()) el.removeChild(stale);
  }
  applyTaskSelection(); // 选中态同步 (.sel 高亮 + 勾选框 + 批量按钮)
  $("#nav-dl-cnt").textContent = tasks.filter(t => t.status !== "done").length;
  updateSchedBadge();
  // v0.30.1: 队列缓存只在详情页需要时刷新 (旧版每个 600ms 轮询空转一次 IPC)
  if (App.Queues && curView === "detail") App.Queues().then(qs => { schedQueuesCache = qs || []; }).catch(() => {});
  // v0.34.0: dt-queue 的 change 监听改为 document 级事件委托 —— 旧版绑在
  // renderList 里、对象是上一个 tick 刚创建且本 tick 就被 renderDetail 整体
  // 替换的 select, 活 select 恒无监听, 快速改队列静默丢失 (监听移到委托层
  // 后不受 600ms 重绘影响)。
  const sp = tasks.filter(t => t.status === "down").reduce((a, t) => a + Math.max(0, t.speed), 0);
  $("#gs-text").textContent = Math.max(0, sp).toFixed(1) + " MB/s";
  $("#global-speed").classList.toggle("live", sp > 0);
  // 筛选行的速度显示 (v0.26.1: 速度曲线 canvas 改纯文本)
  const sn = $("#speed-now-text");
  if (sn) sn.textContent = sp.toFixed(1) + " MB/s";
  const snPill = $("#speed-now");
  if (snPill) snPill.classList.toggle("live", sp > 0);
}

// ---- 任务详情 ----
// v0.35.0: 详情页重数据 (日志/分段表) 按需拉取 —— States 轮询不再承载
// (见 engine.TaskDetailView), 打开详情时取一次, 轮询期间跟随刷新。
let detailExtra = { id: "", logs: [], chunks: [] };
let detailExtraSeq = 0;
async function loadDetailExtra(id) {
  const seq = ++detailExtraSeq;
  try {
    const dx = await App.TaskDetail(id);
    if (seq !== detailExtraSeq || curTaskId !== id) return;
    detailExtra = { id, logs: dx.logs || [], chunks: dx.chunks || [] };
    // v0.35.3 修复: 旧版这里调 loadDetailExtra(curTaskId) —— **自递归**
    // (打开详情页 → 无限循环发 TaskDetail IPC, 页面假死/元素引用失效)。
    // 只重渲染即可; 轮询时的刷新走 pollTasks → loadDetailExtra。
    if (curView === "detail") renderDetail();
  } catch (e) {}
}
function openDetail(id) {
  curTaskId = id;
  detailExtra = { id, logs: [], chunks: [] };
  $("#view-dl").hidden = true;
  $("#view-detail").hidden = false;
  curView = "detail";
  loadDetailExtra(id);
  renderDetail();
}
$("#btn-back").addEventListener("click", () => { $("#view-detail").hidden = true; $("#view-dl").hidden = false; curView = "dl"; });
$$(".dtab").forEach(t => t.addEventListener("click", () => { curTab = t.dataset.dt; renderDetail(); }));

function renderDetail() {
  const d = tasks.find(t => t.id === curTaskId);
  if (!d) { $("#view-detail").hidden = true; $("#view-dl").hidden = false; curView = "dl"; return; }
  // v0.33.0: 交互守卫 —— 队列下拉 (#dt-queue) 展开中/聚焦时跳过本轮全量重建,
  // 否则 600ms 轮询把原生下拉弹层连根销毁 (选到一半消失)。焦点移开即恢复。
  if (document.activeElement && document.activeElement.id === "dt-queue") return;
  const pct = d.size > 0 ? Math.min(100, (d.done / d.size) * 100) : 0;
  $("#dt-name").textContent = d.name;
  $("#dt-name").title = d.name;
  // v0.28.1: 状态胶囊只报状态, 不再带速度 —— 大进度条里已有完整的一份
  // (0.9 MB/s · 59.7%), 头部再报一遍纯属重复 (用户点名去掉了)
  $("#dt-status").textContent = d.status === "down" ? "下载中"
    : d.status === "paused" ? "已暂停"
    : d.status === "queued" ? "排队中"
    : d.status === "probing" ? "探测中"
    : d.status === "scheduled" ? "定时中"
    : d.status === "error" ? "失败"
    : d.hashing ? "校验中…" : "完成";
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
    // 大进度条: 速度/百分比居中显示 (IDM 式), 来源行带健康度, 状态行收拢剩余/已用/平均
    const speedTxt = d.status === "down" ? ` · ${d.speed.toFixed(1)} MB/s` : "";
    const dEta = etaSecOf(d);
    const stRow = d.status === "down"
      ? `<span>剩余 <b>${dEta > 0 ? fmtEta(dEta) : "--"}</b></span>
         <span>已用 <b>${d.elapsed_sec > 0 ? fmtEta(d.elapsed_sec) : "--"}</b></span>
         <span>平均 <b>${d.avg_speed > 0 ? d.avg_speed.toFixed(1) + " MB/s" : "--"}</b></span>
         <span>${d.conns} 连接</span>`
      : d.status === "done"
      ? `<span>下载完成 · 用时与平均速度见下载历史</span>`
      : "";
    const srcRows = stats.length
      ? stats.map((p, i) => {
          const w = d.done > 0 ? (p.bytes / d.done) * pct : 0;
          const health = p.down ? '<span style="color:var(--danger)">已停用</span>'
            : p.blocked ? '<span style="color:var(--warn)">已禁用</span>'
            : p.fails > 0 ? '<span style="color:var(--warn)">降级中</span>' : "";
          // v0.19.0: 有 host 的节点行给禁用/启用开关 (任务级, 即时生效)
          const nodeBtn = p.host
            ? `<button class="ibtn" data-act="nodeblock" data-id="${d.id}" data-host="${esc(p.host)}" data-blocked="${p.blocked ? 1 : 0}" title="${p.blocked ? "恢复该节点供流" : "禁止该节点为此任务供流 (即时生效)"}">${p.blocked ? ico("play") : ico("pause")}</button>`
            : "";
          return `<div class="srcrow"><span class="sw ${srcColor(i)}"></span><b>${esc(p.label)}</b>
            <span>${fmtSize(p.bytes)} · ${p.segs} 段</span>${health}${nodeBtn}
            <span style="margin-left:auto;width:160px"><div class="bar" style="height:5px"><div class="seg ${srcColor(i)}" style="width:${(p.bytes / Math.max(1, d.done) * 100).toFixed(1)}%"></div></div></span></div>`;
        }).join("")
      : d.proto === "BT/磁力"
        ? `<div class="srcrow"><span class="sw one"></span><span>BT/磁力 · Peer/做种动态见「日志」页签</span></div>`
        : `<div class="srcrow"><span class="sw one"></span><span>${srcLabels.length || 1} 源</span></div>`;
    $("#dt-ov").innerHTML = `<div class="card">
      <div class="pbar-lg${pct < 25 ? " pct-low" : ""}">
        <div class="pfill-lg" style="width:${pct.toFixed(1)}%"></div>
        <div class="pbar-text">${d.status === "down" ? `${d.speed.toFixed(1)} <small>MB/s</small>` : (d.status === "queued" ? "" : (STATUS_LABEL[d.status] || ""))}</div>
        <div class="pbar-text pbar-pct">${pct.toFixed(1)}%</div>
      </div>
      ${stRow ? `<div class="strow">${stRow}</div>` : ""}
      <div class="srcrows" style="margin-top:10px">${srcRows}</div>
      <div class="contrib" style="margin-top:8px"><span>${fmtSize(d.done)} / ${fmtSize(d.size)}</span></div>
      </div>
      <div class="card"><div class="kvgrid">
        <div class="kv"><span class="k">类型</span><span>${esc(d.proto)}</span></div>
        <div class="kv"><span class="k">状态</span><span>${d.status === "down" ? "下载中 · " + d.conns + " 连接" : d.status === "queued" ? "排队中 · 第 " + (d.queue_pos || "?") + " 位" : (STATUS_LABEL[d.status] || esc(d.status))}</span></div>
        <div class="kv"><span class="k">来源数</span><span>${srcLabels.length || 1}</span></div>
        <div class="kv"><span class="k">队列</span><span><select class="tselect" id="dt-queue" style="height:26px;font-size:11.5px" data-dtid="${d.id}">${(() => { const names = schedQueuesCache.map(q => q.name); const cur = d.queue || "main"; if (!names.includes(cur)) names.unshift(cur); if (!names.includes("main")) names.push("main"); return names.map(n => `<option value="${esc(n)}" ${cur === n ? "selected" : ""}>${esc(n)}</option>`).join(""); })()}</select></span></div>
        <div class="kv"><span class="k">保存位置</span><span style="user-select:text;max-width:340px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="${esc(d.path)}">${esc(d.path)} <button class="btn" data-act="opendir" data-path="${esc(d.path)}" style="padding:2px 8px;font-size:11px">打开目录</button>${d.status === "done" ? ` <button class="btn" data-act="openfile" data-path="${esc(d.path)}" style="padding:2px 8px;font-size:11px">打开文件</button>` : ""}</span></div>
        <div class="kv"><span class="k">创建时间</span><span>${esc(d.created)}</span></div>
        <div class="kv"><span class="k">SHA-256</span><span>${shaCell(d)}${d.status === "done" && (d.path || "").toLowerCase().endsWith(".zip") ? ` <button class="btn" data-act="zipview" data-path="${esc(d.path)}" style="padding:2px 8px;font-size:11px">ZIP 内容</button>` : ""}</span></div>
      </div></div>
      ${d.error ? `<div class="card" style="color:var(--danger)">${esc(d.error)}${d.retry_in > 0 ? `<span style="color:var(--warn)"> — ${d.retry_in >= 90 ? Math.round(d.retry_in / 60) + " 分钟" : d.retry_in + " 秒"}后自动重试</span>` : ""}</div>` : ""}`;
  }
  $("#dt-ov").hidden = curTab !== "ov";


  if (curTab === "blocks") {
    // v0.35.0: 分段表来自 TaskDetail 按需拉取 (detailExtra), 不再进 States
    const dxChunks = detailExtra.id === d.id ? detailExtra.chunks : [];
    const totalBlocks = dxChunks.length;
    const doneB = dxChunks.filter(c => c.done).length;
    // 块着色按来源下标 (与来源页签一致)
    const colorOf = (by) => {
      const i = srcLabels.indexOf(by);
      return i >= 0 ? srcColor(i) : "alt";
    };
    // 自适应拆段后段数可能上千 —— 网格别把界面拖垮 (上限 1200 格)
    const MAX_SHOWN = 1200;
    const shown = dxChunks.length > MAX_SHOWN ? dxChunks.slice(0, MAX_SHOWN) : dxChunks;
    const cells = shown.map((c, i) => {
      const cls = c.done ? colorOf(c.by) : (c.by ? "busy" : "");
      const tip = `块 #${i + 1} · ${Math.round(c.start / MB)}~${Math.round(c.end / MB)} MB · 来源 ${c.by || "等待"}`;
      return `<div class="blk ${cls}" title="${esc(tip)}"></div>`;
    }).join("");
    const legend = srcStats.length
      ? srcStats.map((p, i) => `<span><span class="sw ${srcColor(i)}"></span>${esc(p.label)} 已供块</span>`).join("")
      : '<span><span class="sw" style="background:var(--brand)"></span>已下载块</span>';
    const chunkMB = dxChunks.length ? Math.round((dxChunks[0].end - dxChunks[0].start + 1) / MB) : 0;
    const more = dxChunks.length > MAX_SHOWN ? `<span style="color:var(--warn)">仅显示前 ${MAX_SHOWN} 块</span>` : "";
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
      ? used.map((p, i) => `<div class="linkrow"><span class="llab">来源 ${esc(p.label)}</span><span class="lurl" style="direction:ltr">${esc((d.source_urls || [])[i] || p.label)}</span><span class="lurl" style="flex:none;color:var(--muted)">${fmtSize(p.bytes)}</span></div>`).join("")
      : `<div class="linkrow"><span class="llab">来源</span><span class="lurl" style="direction:ltr;color:var(--muted)">${esc((d.sources || []).join(", ") || d.source || "—")}</span></div>`;
    $("#dt-links").innerHTML = `<div class="card">${rows}
      <div class="linkrow"><span class="llab">说明</span><span class="lurl" style="direction:ltr;color:var(--muted)">分段按来源轮转分配, 单源故障自动切换</span></div></div>`;
  }
    if (curTab === "logs") {
    // 日志页签: 任务事件时间线 (v0.25.0)
    const logs = detailExtra.id === d.id ? detailExtra.logs : [];
    $("#dt-logs").innerHTML = `<div class="card" style="padding:10px var(--sp-3);font-family:Consolas,monospace;font-size:11.5px;line-height:1.8">${logs.length ? logs.map(l => `<div style="direction:ltr">${esc(l)}</div>`).join("") : '<div style="color:var(--muted);font-family:inherit">还没有日志 — 开始下载后这里记录事件时间线</div>'}</div>`;
  }
  $("#dt-logs").hidden = curTab !== "logs";
}

// shaCell: 任务详情里的 SHA-256 单元格 (校验中 / 指纹+复制 / 校验结论)。
function shaCell(d) {
  if (d.hashing) return '<span style="color:var(--muted)">校验中…</span>';
  if (!d.sha256) return '<span style="color:var(--muted)">—</span>';
  const badge = d.verify === "ok"
    ? ' <span style="color:var(--ok)">✓ 通过</span>'
    : d.verify === "mismatch"
      ? ' <span style="color:var(--danger)">✗ 与预期不符</span>'
      : "";
  return `<code style="user-select:text;font-size:11px" title="${esc(d.sha256)}">${esc(d.sha256.slice(0, 16))}…</code> ` +
    `<button class="btn" data-copy="${esc(d.sha256)}" style="padding:2px 8px;font-size:11px">复制</button>${badge}`;
}

// ---- 新建任务对话框 ----
function openDlg() {
  $("#new-dlg").hidden = false;
  $("#dlg-urls").value = "";
  $("#dlg-proto").textContent = "自动识别: 粘贴链接后检测";
  dlgActiveQuery = "";
  if ($("#dlg-headers")) $("#dlg-headers").value = "";   // v0.20.0 高级区清空
  if ($("#dlg-when")) $("#dlg-when").value = "";
  renderSaveDir();
}
$("#btn-new").addEventListener("click", openDlg);
$("#dlg-cancel").addEventListener("click", () => { $("#new-dlg").hidden = true; });
let dlgActiveQuery = ""; // 新建对话框: 已提示"已在下载"的链接 (避免每次敲键都查询)
$("#dlg-urls").addEventListener("input", function () {
  const v = this.value.trim(), badge = $("#dlg-proto");
  if (!v) { badge.textContent = "自动识别: 粘贴链接后检测"; dlgActiveQuery = ""; return; }
  if (v.startsWith("magnet:")) badge.textContent = "自动识别: BT/磁力 (单文件种子)";
  else if (v.startsWith("ftp://")) badge.textContent = "自动识别: FTP 单源 + 断点续传";
  else if (v.startsWith("sftp://")) badge.textContent = "暂不支持: SFTP (规划中)";
  else if (v.startsWith("http")) {
    // v0.35.5: 徽标与引擎 isHLSURL 同判 (去 query/hash 后看 .m3u8 后缀) ——
    // 实际路由 StartURLAsAdvanced 会自动进 HLS 引擎, 徽标只负责说准
    const first = v.split(/\s+/)[0].toLowerCase();
    const qi = first.search(/[?#]/);
    const bare = qi >= 0 ? first.slice(0, qi) : first;
    badge.textContent = bare.endsWith(".m3u8") ? "自动识别: HLS 流媒体 (.m3u8)" : "自动识别: 直链下载";
  }
  else badge.textContent = "无法识别的协议";
  // v0.27.1: 粘贴的链接如果已经被剪贴板自动建过任务, 当场告知 ——
  // 别等用户点了下载才说"已在下载中"
  const first = extractURLs(v)[0];
  if (first && first !== dlgActiveQuery) {
    dlgActiveQuery = first;
    App.ActiveTaskForURL(first).then(at => {
      if (at && at.active && dlgActiveQuery === first) {
        badge.textContent = `⚠ 该链接已在下载中 (「${at.name}」) — 关闭本窗口即可, 无需重复添加`;
      }
    }).catch(() => {});
  }
});
// v0.34.0: 创建入口在途互斥 —— 处理器首个 await 处让出后, 双击的第二次
// click 会再走一遍 (引擎 startMulti 无同 URL 去重 → 重复建任务, 并发窗口
// 内 resolveConflict 还可能给两个任务同一个 outPath 双写)。与 #cf-ok 的
// confirmCtx 置空模式同款; #batch-ok / 文件库多源下载同批处理。
let dlgOkBusy = false;
$("#dlg-ok").addEventListener("click", async () => {
  if (dlgOkBusy) { toast("正在处理, 请稍候"); return; }
  dlgOkBusy = true;
  // v0.37.7: 处理期间禁用按钮并给提示 —— 原来只静默 return, 用户见界面毫无变化
  // 就以为按钮坏了, 连点几次; 点「取消」也并不能中止已在进行的那次创建
  const btn = $("#dlg-ok");
  const oldText = btn.textContent;
  btn.disabled = true;
  btn.textContent = "处理中…";
  try { await dlgOkGo(); } finally {
    dlgOkBusy = false;
    btn.disabled = false;
    btn.textContent = oldText;
  }
});
async function dlgOkGo() {
  // 多源: 每行一个链接 → 一个任务带多个源, 分段摊给各源并发拉
  // v0.37.0: 磁力链接已支持 (BT 引擎) — 与 http/ftp 同路提交
  const lines = $("#dlg-urls").value.split(/\n/).map(s => s.trim()).filter(Boolean);
  if (!lines.length) { toast("请先粘贴下载链接"); return; }
  const bad = lines.filter(u => !u.startsWith("http") && !u.startsWith("ftp://") && !u.startsWith("magnet:"));
  if (bad.length) { toast("无法识别的链接协议 (支持 http/ftp/磁力)"); return; }
  // v0.27.0: 同一链接只允许一个进行中任务 —— 已在下载的行跳过并提示
  // v0.28.0: 全部都在下载 → 不再只是拒绝, 而是**认领**正在进行的任务:
  // 跳到下载页打开它的详情 (IDM 语义: 点下载看到的就是那个正在下的任务)
  const dup = [];
  let activeId = "";
  for (const u of lines) {
    try {
      const at = await App.ActiveTaskForURL(u);
      if (at && at.active) { dup.push(u); if (!activeId) activeId = at.id; }
    } catch (e) {}
  }
  const usable = lines.filter(u => !dup.includes(u));
  if (!usable.length) {
    // v0.30.2: 认领路径也要收掉新建对话框 —— 旧代码切视图+开详情却把
    // 对话框留在屏上, 用户只能点取消才能"进"应用
    $("#new-dlg").hidden = true;
    showView("dl");
    if (activeId) openDetail(activeId);
    toast("该链接正在下载中 · 已为你定位任务");
    return;
  }
  // v0.20.0 高级选项: 站点认证请求头 + 定时开始 (仅单条链接生效)
  const adv = dlgAdvOpts();
  try {
    // 下载前确认 (v0.12): 先探测文件名/大小, 确认后再开始 (设置可关)。
    // v0.29.0: 剪贴板"不再询问"模式已废除 —— 手动新建始终尊重「下载前确认」
    if (await App.ConfirmDownload()) {
      $("#new-dlg").hidden = true;
      if (dup.length) toast(`已跳过 ${dup.length} 条正在下载中的链接`);
      await openConfirm(usable, adv);
      return;
    }
    await startFromDlg(usable, adv);
    if (dup.length) toast(`已创建 ${usable.length} 个任务 · ${dup.length} 条已在下载中已跳过`);
  } catch (err) { toast("创建失败: " + friendlyErr(err)); }
}

// dlgAdvOpts: 收集新建对话框的高级区 (headers 文本 + 定时时刻), 单链接用
function dlgAdvOpts() {
  const headers = $("#dlg-headers") ? $("#dlg-headers").value.trim() : "";
  const startAt = $("#dlg-when") && $("#dlg-when").value
    ? $("#dlg-when").value.replace("T", " ") : "";
  const used = !!(headers || startAt);
  return { headers, startAt, used };
}

async function startFromDlg(lines, adv) {
  adv = adv || { headers: "", startAt: "", used: false };
  // v0.37.0: 磁力行 → BT 引擎 (与 http/ftp 行同路提交; 请求头/定时对
  // 磁力无意义, 有则说明一句)。磁力与普通链接可混合提交。
  const magnets = lines.filter(u => u.startsWith("magnet:"));
  const others = lines.filter(u => !u.startsWith("magnet:"));
  if (magnets.length && adv.used) toast("高级选项 (请求头/定时) 不适用于磁力任务, 已忽略");
  for (const mg of magnets) {
    await App.StartMagnet(mg, "", saveDir, 8);
  }
  if (!others.length) {
    toast(magnets.length === 1 ? "BT/磁力任务已创建 · 正在获取种子元数据" : `已创建 ${magnets.length} 个 BT/磁力任务`);
    $("#new-dlg").hidden = true;
    showView("dl");
    await pollTasks();
    return;
  }
  lines = others;
  if (lines.length === 1) {
    await App.StartURLAsAdvanced(lines[0], "", saveDir, 8, "", adv.headers, adv.startAt);
    toast(adv.startAt ? "定时任务已创建 · 到点自动开始" : "任务已创建 · 分段下载已开始");
  } else {
    if (adv.used) toast("高级选项 (请求头/定时) 仅支持单条链接, 已忽略");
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
}

// ---- 下载前确认对话框 (v0.12): 探测 → 文件名/目录/连接数/冲突策略 可改 ----
let confirmCtx = null; // { url, lines, seq }
let confirmSeq = 0;

async function openConfirm(lines, adv) {
  // v0.25.5: seq 令牌 —— 连续复制时新对话框会重建 confirmCtx, 旧探测的
  // 回调靠 seq 识别自己已过期, 不再把上一条链接的字段写进当前对话框
  // (旧版只判 null, 连串复制时字段互相串)。
  const seq = ++confirmSeq;
  confirmCtx = { url: lines[0], lines, seq, adv: adv || { headers: "", startAt: "", used: false } };
  $("#cf-warn").textContent = "";
  // v0.25.5: 任务先行 —— 立即可点 (引擎拿到任务后自己在后台探测定型),
  // 探测结果只用于回填文件名/大小; 探出磁盘不足再把按钮按住。
  $("#cf-ok").disabled = false;
  $("#cf-size").textContent = "正在获取文件大小…"; // v0.35.3: 面向用户, 不说"引擎会重新探测"
  $("#cf-range").textContent = "—";
  $("#cf-name").value = "";
  $("#cf-dir").textContent = saveDir || defaultDir || "—";
  $("#confirm-dlg").hidden = false;
  // v0.27.0: 该链接已有进行中任务 → 警示 (v0.29.0 语义对齐: 点「开始下载」
  // 将直接定位该任务, 不重复创建 —— 与新建对话框行为一致)。
  // 注意必须并入探测回调统一计算 —— 探测回填会重写 cf-warn, 各写各的会互相覆盖。
  let activeName = "";
  let activeId = "";
  try {
    const at = await App.ActiveTaskForURL(lines[0]);
    if (at && at.active) { activeName = at.name; activeId = at.id; }
  } catch (e) {}
  if (!confirmCtx || confirmCtx.seq !== seq) return;
  const activeWarn = activeName ? `该链接正在下载中 (「${activeName}」) — 点「开始下载」将直接定位该任务, 不会重复创建` : "";
  if (activeWarn) $("#cf-warn").textContent = activeWarn;
  // v0.37.0: 磁力链接不走 ProbeURL (BT 任务无远端文件可探 — 元数据在
  // 开始后由 BT 引擎获取), 直接给出 BT 说明并放开按钮。
  if (lines[0].startsWith("magnet:")) {
    if (!$("#cf-name").value.trim()) {
      $("#cf-name").value = magnetNameOf(lines[0]);
    }
    $("#cf-size").textContent = "BT/磁力任务 · 大小在开始后由种子元数据确定";
    $("#cf-range").textContent = "BT/磁力";
    $("#cf-warn").textContent = activeWarn;
    $("#cf-ok").disabled = false;
    return;
  }
  try {
    const p = await App.ProbeURL(lines[0]);
    if (!confirmCtx || confirmCtx.seq !== seq) return; // 已取消/已被新复制取代
    // v0.31.0: 用户已输入的自定义名不被探测回填覆盖
    if (!$("#cf-name").value.trim()) {
      $("#cf-name").value = p.name;
    }
    $("#cf-size").textContent = p.size > 0 ? fmtSize(p.size) : "大小未知";
    $("#cf-range").textContent = p.range_ok ? "支持分段" : "不支持分段 · 单流";
    let warn = "";
    if (p.size > 0 && p.free >= 0 && p.free < p.size) {
      warn = `磁盘空间不足: 需要 ${fmtSize(p.size)}, 目标盘仅剩 ${fmtSize(p.free)}`;
    } else if (activeName) {
      warn = activeWarn;
    }
    $("#cf-warn").textContent = warn;
    $("#cf-ok").disabled = warn !== "" && warn.startsWith("磁盘"); // 只有磁盘不足拦按钮, 警示不拦
  } catch (err) {
    if (!confirmCtx || confirmCtx.seq !== seq) return;
    $("#cf-size").textContent = "探测失败";
    $("#cf-warn").textContent = String(err).replace(/^错误: /, "") + " — 仍可尝试开始" + (activeWarn ? " · " + activeWarn : "");
    $("#cf-ok").disabled = false;
  }
}
$("#cf-never").addEventListener("click", async () => {
  // v0.35.3: 永久关闭剪贴板自动弹窗 (设置页可再开启)
  confirmCtx = null;
  $("#confirm-dlg").hidden = true;
  try {
    await App.SetClipboardMonitor(false);
    const cb = $("#set-clipboard");
    if (cb) cb.checked = false;
    toast("已关闭剪贴板自动弹窗 · 可在设置里重新开启");
  } catch (e) { toast("关闭失败: " + friendlyErr(e)); }
});
$("#cf-cancel").addEventListener("click", () => { confirmCtx = null; $("#confirm-dlg").hidden = true; });
$("#cf-ok").addEventListener("click", async () => {
  if (!confirmCtx) return;
  const name = $("#cf-name").value.trim();
  const conns = parseInt($("#cf-conns").value, 10) || 8;
  const policy = $("#cf-policy").value;
  // v0.26.5: 先把要用的字段全部取快照再置空 —— v0.20.0 起这里在置空之后
  // 才读上下文的 adv 字段, 单链接点「开始下载」必抛 TypeError (任务永远
  // 创建不出来), 用户看到的就是 "创建失败: Cannot read properties of null"
  const lines = confirmCtx.lines;
  const url = confirmCtx.url;
  const adv = confirmCtx.adv || { headers: "", startAt: "" };
  confirmCtx = null;
  // v0.34.1: 只收自己打开的框 —— 处理器在 await 处让出期间, 剪贴板新链接
  // 可能已弹出新的确认框 (P3-1 竞态); 无条件 hidden 会把新框瞬间拍灭。
  // confirmCtx 非空 = 有更新的框在屏上, 留给用户处理。
  const closeMine = () => { if (!confirmCtx) $("#confirm-dlg").hidden = true; };
  try {
    // v0.29.0: 链接已在下载 → 认领而非重复创建 (IDM 语义: 点开始看到的就是
    // 那个正在进行的任务); 警示文案在打开时已说明这一点。
    // v0.36.0: 定位逻辑收敛到 claimActiveTask (与剪贴板路径同形)
    const claimed = await claimActiveTask(url);
    if (claimed) {
      closeMine();
      return;
    }
    if (lines.length > 1) {
      // v0.37.0: 磁力行 → BT 引擎, 其余行 → 多源合并 (混合粘贴同批提交)
      const magnets = lines.filter(u => u.startsWith("magnet:"));
      const others = lines.filter(u => !u.startsWith("magnet:"));
      for (const mg of magnets) {
        await App.StartMagnet(mg, "", saveDir, conns);
      }
      if (others.length) {
        const sources = others.map(u => {
          let host = u;
          try { host = new URL(u).host; } catch (e) {}
          return { url: u, label: host, kind: "url" };
        });
        await App.StartMultiTask(name || "多源任务", sources, saveDir, conns);
      }
      toast("已创建 " + lines.length + " 个任务" + (magnets.length ? " · 磁力任务正在获取种子元数据" : ""));
    } else if (url.startsWith("magnet:")) {
      // v0.37.0: 磁力 → StartMagnet (用户在确认框改的名作为任务名, 空 = dn 兜底)
      await App.StartMagnet(url, name, saveDir, conns);
      toast("BT/磁力任务已创建 · 正在获取种子元数据");
    } else {
      await App.StartURLAsAdvanced(url, name, saveDir, conns, policy, adv.headers, adv.startAt);
      toast("任务已创建 · 分段下载已开始");
    }
    closeMine();
    showView("dl");
    await pollTasks();
  } catch (err) {
    // v0.30.1: 失败也收掉对话框 —— confirmCtx 已置空, 留在屏上就是死按钮
    closeMine();
    toast("创建失败: " + friendlyErr(err));
  }
});
$("#cf-chgdir").addEventListener("click", pickDir);

// ---- 关闭询问对话框 (Windows 惯例: 首次询问 + 不再询问) ----
// 后端 OnBeforeClose 拦下首次关闭并 emit close-requested (带正在下载数)。
window.runtime?.EventsOn?.("close-requested", (data) => {
  const active = data && data.active ? data.active : 0;
  $("#close-warn").hidden = !active;
  $("#close-warn-text").textContent = `有 ${active} 个任务正在下载/排队 — 放到托盘可让下载继续`;
  $("#close-dlg").hidden = false;
});
$("#close-tray").addEventListener("click", () => resolveClose("tray"));
$("#close-exit").addEventListener("click", () => resolveClose("exit"));
async function resolveClose(action) {
  const remember = $("#close-remember").checked;
  $("#close-dlg").hidden = true;
  // v0.37.7: 失败要有反馈 —— 原来 catch 吞掉, 用户看到对话框消失、程序既不退出
  // 也不缩托盘、也没有任何文字, 以为程序崩了
  try {
    await App.ResolveClose(action, remember);
    if (action === "tray") toast("已缩到托盘 · 下载继续 · 点托盘图标唤回");
  } catch (e) {
    toast("操作失败: " + String(e && e.message || e));
    $("#close-dlg").hidden = false; // 失败就把对话框放回去, 让用户能重试
  }
}

// ---- 批量导入 (v0.21.0, IDM 剪贴板批量下载): 粘贴文本 → 提取链接 →
// 勾选列表 (逐条探测大小/类型) → 类型过滤 → 批量下载勾选项 ----

// batchItems: 解析出的待选列表 [{url, name, ext, size, checked, probing}]
// batchFilter: 当前类型过滤 (null = 全部); 探测完成后聚合出扩展名 chips
let schedQueuesCache = [];
let batchItems = [], batchFilter = null, batchProbeSeq = 0;
// v0.26.3 打磨: 列头排序 / 文件名搜索 / Shift 范围选择锚点 (IDM 批量窗口同款)
let batchSort = { key: null, dir: 1 }; // key ∈ null|"name"|"size"|"ext"; null = 导入原序
let batchQuery = "";
let batchAnchor = null;

// extractURLs: 从任意文本提取 http(s)/ftp/磁力 链接 —— 段落/聊天记录/文档
// 整段粘贴也行; 断点按常见边界字符 (引号/尖括号/中文标点/空白) 截断。
// v0.34.0: 与引擎 ExtractURLs 语义对齐 (此前分叉: 合法 URL 含 ()/,/; 被
// 截断、IPv6 方括号 host 提不出、无 100 上限) —— 批量粘贴与剪贴板 prefill
// 的二道手解析不再产出坏 URL。实现镜像 extract.go: 方括号 host 先抓占位,
// 尾部标点剥离 + 括号配平, 按文本顺序, 上限 100。
// v0.37.0: 增加磁力链接 (magnet:?xt=...) 提取 — BT 引擎已开放。
function extractURLs(text) {
  const general = /(?:https?|ftp):\/\/[^\s<>"'）】\]]+/g;
  const bracket = /https?:\/\/\[[^\]\s]+\](?::\d+)?[^\s<>"'）】]*/g;
  const magnetRe = /magnet:\?xt=urn:(?:btih|btmh):[^\s<>"'）】\]]+/gi;
  const trim = (u) => {
    u = u.replace(/[.,;:、。，'"」』]+$/, "");
    while (u.endsWith(")") && (u.match(/\(/g) || []).length < (u.match(/\)/g) || []).length) u = u.slice(0, -1);
    while (u.endsWith("）") && (u.match(/（/g) || []).length < (u.match(/）/g) || []).length) u = u.slice(0, -1);
    while (u.endsWith("]") && (u.match(/\[/g) || []).length < (u.match(/\]/g) || []).length) u = u.slice(0, -1);
    return u;
  };
  const found = []; // {start, u}
  let rest = text;
  let m;
  bracket.lastIndex = 0;
  while ((m = bracket.exec(text)) !== null) {
    found.push({ start: m.index, u: m[0] });
    rest = rest.slice(0, m.index) + " ".repeat(m[0].length) + rest.slice(m.index + m[0].length);
  }
  magnetRe.lastIndex = 0;
  const magnetHits = [];
  while ((m = magnetRe.exec(rest)) !== null) {
    magnetHits.push({ start: m.index, u: m[0] });
    rest = rest.slice(0, m.index) + " ".repeat(m[0].length) + rest.slice(m.index + m[0].length);
    magnetRe.lastIndex = 0; // rest 被重写, 游标复位
  }
  general.lastIndex = 0;
  while ((m = general.exec(rest)) !== null) found.push({ start: m.index, u: m[0] });
  for (const h of magnetHits) found.push({ start: h.start, u: h.u });
  found.sort((a, b) => a.start - b.start);
  const out = [];
  const seen = new Set();
  for (const f of found) {
    const u = trim(f.u);
    if (u && !seen.has(u)) { seen.add(u); out.push(u); if (out.length >= 100) break; }
  }
  return out;
}

// fileNameOf: 从 URL 推断文件名 (解码 path 末段; 空回退 host)
// v0.37.0: 磁力链接取 dn 参数, 无 dn 回退 bt-<hash 前 8 位>。
function fileNameOf(u) {
  if (typeof u === "string" && u.startsWith("magnet:")) return magnetNameOf(u);
  try {
    const p = new URL(u).pathname.split("/").filter(Boolean).pop() || "";
    const d = decodeURIComponent(p);
    return d && d.length <= 120 ? d : new URL(u).host;
  } catch (e) { return u; }
}

// magnetNameOf: 磁力链接的展示名 (dn 参数优先, 回退 bt-<hash8>; 解析失败返回空)。
function magnetNameOf(u) {
  try {
    const q = new URLSearchParams(u.split("?")[1] || "");
    const dn = (q.get("dn") || "").trim();
    if (dn) return dn;
    const m = (u.match(/urn:(?:btih|btmh):([0-9a-zA-Z]+)/) || [])[1] || "";
    return m ? "bt-" + m.slice(0, 8) : "";
  } catch (e) { return ""; }
}

// extOf: 小写扩展名 (无点 = ""; url 参数污染的末端忽略)
function extOf(u) {
  const n = typeof u === "string" && u.includes("://") ? fileNameOf(u) : u;
  const i = n.lastIndexOf(".");
  if (i < 0) return "";
  const e = n.slice(i + 1).toLowerCase();
  return /^[a-z0-9]{1,6}$/.test(e) ? e : "";
}

function openBatch(prefill) {
  if ($("#batch-scrape-zone")) $("#batch-scrape-zone").hidden = true; // 抓取是次级入口, 点链接才展开
  batchItems = []; batchFilter = null; batchProbeSeq++;
  batchSort = { key: null, dir: 1 }; batchQuery = ""; batchAnchor = null;
  $("#batch-title").textContent = prefill ? "检测到剪贴板链接" : "批量导入下载";
  $("#batch-urls").value = prefill ? prefill.join("\n") : "";
  $("#batch-input-zone").hidden = false;
  $("#batch-list-zone").hidden = true;
  $("#batch-reparse").hidden = true;
  $("#batch-picked").hidden = true; // 输入模式没有"已选"概念
  const bs = $("#batch-search");
  if (bs) bs.value = "";
  $("#batch-ok").textContent = "批量下载";
  updateBatchCount();
  // v0.26.2: 弹窗改独立整页 (IDM 同款) —— 窗口最大化列表就最大化
  showView("batch");
  // 剪贴板预填的已经是独立 URL 列表 → 自动解析进勾选列表 (IDM 同款体验)
  if (prefill && prefill.length) batchParse();
}
$("#btn-batch").addEventListener("click", () => openBatch(null));
$("#batch-back").addEventListener("click", () => { clearTimeout(batchAutoTimer); batchAutoTimer = null; showView("dl"); }); // v0.34.0: 防抖定时器不跨视图

function updateBatchCount() {
  $("#batch-count").textContent = extractURLs($("#batch-urls").value).length + " 条";
}
$("#batch-urls").addEventListener("input", updateBatchCount);
// v0.25.1: 粘贴后自动解析进勾选列表 (600ms 防抖, 用户不再需要找按钮)
let batchAutoTimer = null;
$("#batch-urls").addEventListener("input", () => {
  clearTimeout(batchAutoTimer);
  batchAutoTimer = setTimeout(() => {
    if ($("#batch-list-zone").hidden && extractURLs($("#batch-urls").value).length > 0) {
      batchParse();
    }
  }, 600);
});

// batchParse: textarea 文本 → 勾选列表 + 启动异步探测
function batchParse() {
  // v0.33.0: 与引擎 ExtractURLs 同款 100 条上限 —— 旧版前端无上限, 两处
  // 行为不一致; 截断时明示 (引擎剪贴板路径同样截 100, 列表可见)。
  const all = extractURLs($("#batch-urls").value);
  const urls = all.slice(0, 100);
  if (all.length > 100) toast(`链接过多, 已取前 100 条 (共 ${all.length} 条)`);
  if (!urls.length) { toast("文本里没有可识别的链接 (http/ftp/磁力)"); return; }
  batchItems = urls.map(u => ({
    url: u, name: fileNameOf(u), ext: extOf(u),
    size: null, checked: true, probing: true,
  }));
  batchFilter = null;
  $("#batch-input-zone").hidden = true;
  $("#batch-list-zone").hidden = false;
  $("#batch-reparse").hidden = false;
  $("#batch-picked").hidden = false; // 列表模式: 页头显示已选计数
  $("#batch-ok").textContent = "下载勾选项";
  renderBatchList();
  startBatchProbe(++batchProbeSeq);
}

$("#batch-reparse").addEventListener("click", () => {
  $("#batch-input-zone").hidden = false;
  $("#batch-list-zone").hidden = true;
  $("#batch-reparse").hidden = true;
  $("#batch-picked").hidden = true;
  $("#batch-ok").textContent = "批量下载";
  batchProbeSeq++; // v0.34.0: 作废在飞探测 (旧版弃单后旧 worker 继续探测全部剩余链接)
  batchItems = []; batchFilter = null;
  batchSort = { key: null, dir: 1 }; batchQuery = ""; batchAnchor = null;
  const bs = $("#batch-search");
  if (bs) bs.value = "";
});

// Ctrl+Enter 立即解析 (粘贴完不用等防抖)
$("#batch-urls").addEventListener("keydown", (e) => {
  if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); batchParse(); }
});

// startBatchProbe: 并发 4 路逐条探测大小 (ProbeURL), 完成一条刷新一条
async function startBatchProbe(seq) {
  const CONC = 4;
  let cursor = 0;
  const list = batchItems; // v0.30.1: 启动时快照 —— 移除所选重建数组后,
                           // 共享游标不再错位 (剩余条目不会卡"探测中")
  const worker = async () => {
    while (cursor < list.length) {
      if (seq !== batchProbeSeq) return; // 对话框重开/重解析 → 作废
      const it = list[cursor++];
      // v0.37.0: 磁力链接不探测 (无远端文件可探) — 名字取 dn, 大小未知
      if (it.url.startsWith("magnet:")) {
        it.size = 0;
        it.probing = false;
        if (seq === batchProbeSeq) renderBatchList();
        continue;
      }
      try {
        const p = await App.ProbeURL(it.url);
        it.size = p.size > 0 ? p.size : 0;
        const pn = p.name && p.name !== "" ? p.name : it.name;
        it.name = pn;
        it.ext = extOf(pn) || it.ext;
        it.probeFailed = false;
      } catch (e) {
        // v0.37.7: 区分「探测失败(死链/网络问题)」与「服务器不返回大小」——
        // 原来一律 size=0, 两者在 UI 上完全一样, 用户分不出哪些链接已经失效
        it.size = 0;
        it.probeFailed = true;
        it.probeErr = String(e && e.message || e);
      }
      it.probing = false;
      if (seq === batchProbeSeq) renderBatchList();
    }
  };
  await Promise.all(Array.from({ length: Math.min(CONC, batchItems.length) }, worker));
}

// batchExts: 当前列表的扩展名聚合 (探测完成后类型过滤才有意义)
function batchExts() {
  const m = new Map();
  for (const it of batchItems) {
    const e = it.ext || "其它";
    m.set(e, (m.get(e) || 0) + 1);
  }
  return [...m.entries()].sort((a, b) => b[1] - a[1]);
}

function renderBatchFilters() {
  const exts = batchExts();
  $("#batch-filters").innerHTML = exts.length <= 1 ? "" :
    `<button class="btn" data-bf="" style="padding:2px 9px;font-size:11px;${batchFilter === null ? "background:var(--surface-3)" : ""}">全部</button>` +
    exts.map(([e, n]) =>
      `<button class="btn" data-bf="${esc(e)}" style="padding:2px 9px;font-size:11px;${batchFilter === e ? "background:var(--surface-3)" : ""}">${esc(e)} ×${n}</button>`
    ).join("");
}

// batchCmp: 列头排序比较 (size=0/未探测 = 未知, 恒排尾不随升降序变)
function batchCmp(a, b, key, dir) {
  if (key === "size") {
    const av = a.size > 0 ? a.size : -1, bv = b.size > 0 ? b.size : -1;
    if (av < 0 || bv < 0) {
      if (av === bv) return 0;
      return av < 0 ? 1 : -1;
    }
    return (av - bv) * dir;
  }
  const av = String(a[key] || "").toLowerCase(), bv = String(b[key] || "").toLowerCase();
  if (av === bv) return 0;
  return (av < bv ? -1 : 1) * dir;
}

// visibleBatch: 过滤 (类型 chips + 文件名搜索) 只收窄显示, 排序只改展示序;
// 勾选状态始终挂在 batchItems 上, 不受影响
function visibleBatch() {
  let rows = batchFilter === null
    ? batchItems.slice()
    : batchItems.filter(it => (it.ext || "其它") === batchFilter);
  if (batchQuery) rows = rows.filter(it => (it.name || "").toLowerCase().includes(batchQuery));
  if (batchSort.key) rows.sort((x, y) => batchCmp(x, y, batchSort.key, batchSort.dir));
  return rows;
}

// renderBatchSortInd: 列头 ▲▼ 指示 (三态循环: 无 → 升 → 降 → 无, 同文件库表头)
function renderBatchSortInd() {
  $$("#batch-cols .bsort").forEach(el => {
    const on = batchSort.key === el.dataset.bsort;
    el.querySelector(".bind").textContent = on ? (batchSort.dir > 0 ? "▲" : "▼") : "";
    el.style.color = on ? "var(--brand)" : "";
  });
}

// v0.35.3: 批量页的下载状态迷你条 —— 整页设计保留, 但不让用户
// "离开下载页就看不到进度" (点条回下载页)。
function renderBatchDlStat() {
  const bar = $("#batch-dlstat");
  if (!bar) return;
  const act = tasks.filter(t => t.status === "down" || t.status === "queued" || t.status === "probing");
  if (!act.length) { bar.style.display = "none"; return; }
  const sp = act.reduce((a, t) => a + Math.max(0, t.speed), 0);
  const down = act.filter(t => t.status === "down").length;
  const q = act.length - down;
  const bits = [];
  if (down) bits.push(down + " 个正在下载");
  if (q) bits.push(q + " 个排队中");
  if (sp > 0) bits.push(sp.toFixed(1) + " MB/s");
  const tx = $("#batch-dlstat-text");
  if (tx) tx.textContent = bits.join(" · ");
  bar.style.display = "flex";
}

function renderBatchList() {
  renderBatchFilters();
  renderBatchSortInd();
  const checked = batchItems.filter(it => it.checked);
  const psum = checked.reduce((s, it) => s + (it.size > 0 ? it.size : 0), 0);
  // 页头已选计数 + 勾选项聚合大小 (IDM: 选了什么/多大一目了然)
  // v0.37.7: 勾选项里有探测失败的, 明确标出来 —— 否则用户全选下载后才发现
  // 一半是死链, 以为软件坏了
  const badCount = checked.filter(it => it.probeFailed).length;
  $("#batch-picked").textContent = `已选 ${checked.length}/${batchItems.length}` +
    (psum > 0 ? ` · 共 ${fmtSize(psum)}` : "") +
    (badCount ? ` · ${badCount} 个探测失败` : "");
  // 探测进度 (全部完成自动隐藏)
  const probing = batchItems.filter(it => it.probing).length;
  const probeEl = $("#batch-probe");
  if (probeEl) {
    probeEl.hidden = probing === 0;
    probeEl.textContent = `探测中 ${batchItems.length - probing}/${batchItems.length}`;
  }
  $("#batch-list").innerHTML = visibleBatch().map(it => `
    <div class="brow${it.checked ? " sel" : ""}" data-bkey="${esc(it.url)}">
      <input type="checkbox" data-burl="${esc(it.url)}" ${it.checked ? "checked" : ""} style="accent-color:var(--brand);flex:none">
      <span class="bname" title="${esc(it.url)}">${esc(it.name)}</span>
      ${it.probing ? '<span class="bsz">探测中…</span>'
        : it.probeFailed ? `<span class="bsz" style="color:var(--danger)" title="${esc(it.probeErr || "")}">探测失败</span>`
        : it.size > 0 ? `<span class="bsz">${fmtSize(it.size)}</span>`
        : '<span class="bsz">大小未知</span>'}
      ${it.ext ? `<span class="pill bext">${esc(it.ext)}</span>` : '<span class="bext"></span>'}
    </div>`).join("") || '<div style="padding:14px;text-align:center;color:var(--muted);font-size:12px">' +
      (batchItems.length ? "没有匹配的条目 (换个搜索词或清除类型过滤)" : "列表为空 — 点「← 返回」重新粘贴") + '</div>';
  renderBatchDlStat();
}

// 行点击 = 切换勾选 (v0.26.2 行从 label 改 div 以支持框选; label 的整行点击语义在这里补回)
// v0.26.3: Shift+点击 = 从锚点行到点击行范围勾选 (IDM 同款); 普通/Ctrl+点击记锚点
$("#batch-list").addEventListener("click", (e) => {
  if (e.target.closest("input")) return; // 勾选框自己吃掉点击 (change 事件处理)
  const row = e.target.closest(".brow");
  if (!row) return;
  const url = row.dataset.bkey;
  const vis = visibleBatch();
  const idx = vis.findIndex(it => it.url === url);
  if (e.shiftKey && batchAnchor) {
    const ai = vis.findIndex(it => it.url === batchAnchor);
    if (ai >= 0 && idx >= 0) {
      const lo = Math.min(ai, idx), hi = Math.max(ai, idx);
      for (let i = lo; i <= hi; i++) vis[i].checked = true;
    }
  } else {
    const it = batchItems.find(x => x.url === url);
    if (it) it.checked = !it.checked;
    batchAnchor = url;
  }
  renderBatchList();
});

// 列头点击排序 (三态循环: 无 → 升 → 降 → 无)
$("#batch-cols").addEventListener("click", (e) => {
  const th = e.target.closest("[data-bsort]");
  if (!th) return;
  const key = th.dataset.bsort;
  if (batchSort.key !== key) batchSort = { key: key, dir: 1 };
  else if (batchSort.dir === 1) batchSort = { key: key, dir: -1 };
  else batchSort = { key: null, dir: 1 };
  renderBatchList();
});

// 文件名搜索 (纯展示过滤)
$("#batch-search").addEventListener("input", function () {
  batchQuery = (this.value || "").trim().toLowerCase();
  renderBatchList();
});

// 反选 / 移除所选 (IDM 批量窗口同款: 从列表剔除不要的条目)
$("#batch-invert").addEventListener("click", () => {
  batchItems.forEach(it => it.checked = !it.checked);
  renderBatchList();
});
$("#batch-remove").addEventListener("click", () => {
  const n = batchItems.filter(it => it.checked).length;
  if (!n) { toast("先勾选要移除的条目"); return; }
  batchItems = batchItems.filter(it => !it.checked);
  // 当前类型过滤可能已无对应条目 → 复位, 免得列表"看起来空了"
  if (batchFilter && !batchItems.some(it => (it.ext || "其它") === batchFilter)) batchFilter = null;
  renderBatchList();
  toast(`已从列表移除 ${n} 条 (重新粘贴可恢复)`);
});

$("#batch-list").addEventListener("change", (e) => {
  const cb = e.target.closest("[data-burl]");
  if (!cb) return;
  const it = batchItems.find(x => x.url === cb.dataset.burl);
  if (it) it.checked = cb.checked;
  // v0.30.1: 行高亮与勾选态同步 (框选/渲染一致)
  const row = cb.closest(".brow");
  if (row) row.classList.toggle("sel", cb.checked);
  const picked = batchItems.filter(x => x.checked).length;
  $("#batch-picked").textContent = `已选 ${picked}/${batchItems.length}`;
});
$("#batch-filters").addEventListener("click", (e) => {
  const b = e.target.closest("[data-bf]");
  if (!b) return;
  batchFilter = b.dataset.bf === "" ? null : b.dataset.bf;
  renderBatchList();
});
$("#batch-all").addEventListener("click", () => { batchItems.forEach(it => it.checked = true); renderBatchList(); });
$("#batch-none").addEventListener("click", () => { batchItems.forEach(it => it.checked = false); renderBatchList(); });

// 站点抓取 (v0.25.0): 网页 → 链接 → 勾选列表 (IDM Site Grabber 简版)
$("#batch-dlstat").addEventListener("click", () => showView("dl"));
// v0.35.3: 批量页的"关闭剪贴板监视"链接
$("#batch-off-clip").addEventListener("click", async (e) => {
  e.preventDefault();
  try {
    await App.SetClipboardMonitor(false);
    const cb = $("#set-clipboard");
    if (cb) cb.checked = false;
    toast("已关闭剪贴板自动弹窗 · 可在设置里重新开启");
  } catch (err) { toast("关闭失败: " + err); }
});
$("#btn-scrape").addEventListener("click", async () => {
  const pageURL = $("#scrape-url").value.trim();
  if (!pageURL.startsWith("http")) { toast("填网页地址 (http/https)"); return; }
  $("#scrape-status").textContent = "抓取中…";
  try {
    const links = await App.ScrapePage(pageURL);
    if (!links || !links.length) { $("#scrape-status").textContent = "页面上没有提取到链接"; return; }
    $("#scrape-status").textContent = "提取到 " + links.length + " 个链接";
    $("#batch-urls").value = links.join("\n");
    setTimeout(batchParse, 100);
  } catch (err) { $("#scrape-status").textContent = "抓取失败: " + err; }
});
$("#btn-scrape-open").addEventListener("click", () => {
  $("#batch-scrape-zone").hidden = false;
  $("#batch-input-zone").hidden = true;
  // v0.35.0: 重新打开时清空上次输入与状态 (旧版残留, 用户以为是新任务)
  $("#scrape-url").value = "";
  $("#scrape-status").textContent = "";
  $("#scrape-url").focus();
});
$("#btn-scrape-back").addEventListener("click", () => {
  $("#batch-scrape-zone").hidden = true;
  $("#batch-input-zone").hidden = false;
  $("#batch-urls").focus();
});
$("#zip-dlg-close").addEventListener("click", () => { $("#zip-dlg").hidden = true; });
let batchOkBusy = false; // v0.34.0: 双击互斥 (同 #dlg-ok)
$("#batch-ok").addEventListener("click", async () => {
  if (batchOkBusy) { toast("正在处理, 请稍候"); return; }
  batchOkBusy = true;
  // v0.37.7: 处理期间禁用按钮并给提示 (同 #dlg-ok)
  const btn = $("#batch-ok");
  const oldText = btn.textContent;
  btn.disabled = true;
  btn.textContent = "处理中…";
  try { await batchOkGo(); } finally {
    batchOkBusy = false;
    btn.disabled = false;
    btn.textContent = oldText;
  }
});
async function batchOkGo() {
  // 列表模式: 只下载勾选项; 输入模式 (未解析): 全量提交 (旧行为兜底)
  let urls;
  if (batchItems.length) {
    urls = batchItems.filter(it => it.checked).map(it => it.url);
    if (!urls.length) { toast("请先勾选要下载的文件"); return; }
  } else {
    urls = batchURLs();
    if (!urls.length) { toast("请先粘贴下载链接 (http/https/磁力)"); return; }
  }
  // v0.27.0: 已在下载中的链接跳过不重复建
  const active = [];
  for (const u of urls) {
    try {
      const at = await App.ActiveTaskForURL(u);
      if (at && at.active) active.push(u);
    } catch (e) {}
  }
  if (active.length) {
    urls = urls.filter(u => !active.includes(u));
    if (!urls.length) { toast("所选链接都在下载中, 未重复添加"); return; }
  }
  const n = urls.length;
  showView("dl"); // v0.26.2 起批量是整页, 提交即回下载页
  // v0.25.5: 任务先行 —— 后端立即建任务入列 (探测转后台), 列表马上有行
  toast("正在创建 " + n + " 个任务…" + (active.length ? ` (${active.length} 条正在下载中已跳过)` : ""));
  batchProbeSeq++;
  // v0.37.0: 磁力行 → BT 引擎 (StartMagnet), 其余行 → 批量 HTTP 导入
  const magnets = urls.filter(u => u.startsWith("magnet:"));
  const others = urls.filter(u => !u.startsWith("magnet:"));
  (async () => {
    for (const mg of magnets) {
      try { await App.StartMagnet(mg, "", saveDir, 8); } catch (err) { toast("磁力添加失败: " + String(err).slice(0, 80)); }
    }
  })();
  if (others.length) {
    App.StartURLBatch(others, saveDir, 8).then(results => {
      const fail = results.filter(r => r.err);
      // v0.25.5: 失败要给原因 (重名已在列表/磁盘不足), 别让用户对着空列表猜
      const reason = fail.length ? " · " + (fail[0].err || "").slice(0, 60) + (fail.length > 1 ? ` 等 ${fail.length} 条` : "") : "";
      toast("已创建 " + (results.length - fail.length) + " / " + results.length + " 个任务" + reason);
      pollTasks();
    }).catch(err => { toast("批量导入失败: " + friendlyErr(err)); });
  }
  await pollTasks();
}

function batchURLs() {
  // v0.37.0: 磁力链接放行 (BT 引擎) — 输入模式全量提交兜底也认磁力
  return $("#batch-urls").value.split(/\n/).map(s => s.trim()).filter(s => /^(?:(?:https?|ftp):\/\/|magnet:\?xt=)/.test(s));
}

// 剪贴板监视 (v0.29.0, IDM 同款): 后端检测到链接 → 自动弹出「添加下载任务」框
// (预填文件名/大小) —— 点「开始下载」才创建任务开始下载; 没点 → 列表不出现,
// 一个字节都不跑。单链接走确认框, 多链接走批量勾选列表。
// v0.34.1: 同载荷去重 (前端二道保险, 与引擎侧 dedup 独立) —— 批量页正开
// 着同一批链接时重弹会清掉用户的勾选; 确认框开着同一链接时重弹会闪屏
// 重置探测。"点了下载对话框又弹回来挡在前面"的主修复在引擎侧 (URL 列表
// 去重), 这里兜住 10 秒窗口之外的重复事件。
let lastClipSig = "";
window.runtime?.EventsOn?.("clipboard:urls", async (urls) => {
  if (!Array.isArray(urls) || !urls.length) return;
  // v0.37.0: 磁力链接已支持 (BT 引擎) — 与普通链接同路: 单链接确认框,
  // 多链接批量勾选; 混合时提示一句 (不再有"规划中"拦截)。
  const magnets = urls.filter(u => u.startsWith("magnet:"));
  const others = urls.filter(u => !u.startsWith("magnet:"));
  if (magnets.length && others.length) {
    toast(`检测到 ${magnets.length} 个磁力链接 · 与其它链接一起进入添加流程`);
  }
  const sig = urls.join("\n");
  if (sig === lastClipSig && (curView === "batch" || !$("#confirm-dlg").hidden)) return;
  // v0.37.7: 批量页/确认框开着时, 新的剪贴板内容不要把它们重置 ——
  // 原来 openBatch 会清掉 batchItems 和 textarea, 用户整理好的 50 条链接和
  // 勾选全没了 (无任何提示); 确认框里改好的文件名也被清空。
  // 这里只提示, 由用户自己决定要不要替换。
  if (curView === "batch" && batchItems.length) {
    toast("检测到新的剪贴板链接 · 已保留当前批量列表 (刷新页面可重新载入)");
    lastClipSig = sig;
    return;
  }
  lastClipSig = sig;
  if (urls.length === 1) {
    // v0.34.1: 链接已有进行中任务 → 不弹框直接定位 (IDM 语义: 点开始看到
    // 的就是那个任务)。旧版弹一个"已在下载中"警示框挡在前面, 点开始也只
    // 是定位 —— 纯噪音。v0.36.0: 收敛到 claimActiveTask。
    if (await claimActiveTask(urls[0])) return;
    await openConfirm(urls);
    return;
  }
  openBatch(urls);
});
// 全部完成 + 设置了关机 → 提示 60 秒缓冲
window.runtime?.EventsOn?.("all-done:shutdown", (data) => {
  // v0.35.5: 关机命令起不来时如实告知 (旧版通知与事实脱节)
  if (data && data.ok === false) {
    notify("关机失败", "下载已全部完成, 但关机命令执行失败: " + String(data.err || "").slice(0, 120));
    return;
  }
  notify("即将关机", "全部下载完成, 60 秒后关机 (运行 shutdown /a 可取消)");
});

// ---- 全局暂停/继续 (工具栏, 与托盘菜单同源) ----
// v0.35.1: 一键恢复 (重启后的未完成任务) / 稍后
$("#dl-resume-all").addEventListener("click", async () => {
  const ids = tasks.filter(t => t.status === "paused" && t.done > 0).map(t => t.id);
  for (const id of ids) App.ResumeTask(id);
  resumeHintDismissed = true;
  toast("已继续 " + ids.length + " 个任务");
  await pollTasks();
});
$("#dl-resume-dismiss").addEventListener("click", () => { resumeHintDismissed = true; renderList(); });
$("#btn-pauseall").addEventListener("click", async () => {
  App.PauseAllTasks();
  await pollTasks();
});
$("#btn-resumeall").addEventListener("click", async () => {
  App.ResumeAllTasks();
  await pollTasks();
  toast("已恢复全部暂停/失败的任务");
});

// ---- 集群页 (v0.14): 服务器卡片 + 集群统计 + 节点状态 ----
let clusterBusy = false;
async function refreshCluster(force) {
  if (session.mode !== "cluster" || clusterBusy) return;
  clusterBusy = true;
  $("#cluster-sub").textContent = "加载中…";
  try {
    // v0.36.1: 手动刷新按钮走 ServerCardsRefresh (绕过引擎 30s 缓存取即时数据)
    const cardsP = force && App.ServerCardsRefresh ? App.ServerCardsRefresh() : App.ServerCards();
    const [status, nodes, cards] = await Promise.all([
      App.ClusterStatus(), App.ClusterNodes(), cardsP
    ]);
    renderCluster(status, nodes, cards);
  } catch (err) {
    $("#cluster-sub").textContent = "加载失败: " + err;
  }
  clusterBusy = false;
}

function renderCluster(status, nodes, cards) {
  const online = status.enabled ? status.online_nodes : nodes.filter(n => n.status === "online").length;
  const total = status.enabled ? status.total_nodes : nodes.length;
  $("#cluster-sub").textContent = cards.length + " 台服务器 · " + online + "/" + total + " 节点在线";
  // 统计行
  const stats = [];
  stats.push(["在线节点", status.enabled ? online + " / " + total : online + " / " + nodes.length]);
  if (status.disk_total > 0) stats.push(["磁盘剩余", fmtSize(status.disk_free) + " / " + fmtSize(status.disk_total)]);
  if (status.version) stats.push(["服务端版本", status.version]);
  const diskSum = nodes.reduce((a, n) => a + (n.disk_total || 0), 0);
  if (status.disk_total <= 0 && diskSum > 0) stats.push(["节点磁盘合计", fmtSize(diskSum)]);
  $("#cluster-stats").innerHTML = stats.map(([k, v]) =>
    `<div class="clu-stat"><div class="k">${esc(k)}</div><div class="v">${esc(String(v))}</div></div>`).join("");
  // 降级警告
  const deg = $("#cluster-degraded");
  if (status.enabled && status.degraded) {
    deg.hidden = false;
    deg.innerHTML = "⚠ 集群降级: " + esc(status.degraded_reason || "部分节点离线");
  } else { deg.hidden = true; }
  // 服务器卡片
  $("#srv-cards").innerHTML = cards.length ? cards.map(c => {
    const display = c.nickname || c.username || "—";
    const avatar = c.avatar_url
      ? `<img class="srv-ava" src="${esc(c.avatar_url)}" alt="" onerror="this.style.display='none'">`
      : `<div class="srv-ava srv-ava-fallback">${esc(display.charAt(0).toUpperCase())}</div>`;
    return `<div class="srv-card">${avatar}
      <div class="srv-info">
        <div class="srv-name">${esc(display)}${c.ok ? ' <span class="dot ok-dot"></span>' : ' <span class="dot" style="background:var(--warn)"></span>'}</div>
        <div class="srv-meta">${esc(c.base)}</div>
        <div class="srv-meta">${c.version ? "服务端 " + esc(c.version) : "版本未知"} · 账号 ${esc(c.username)}</div>
      </div></div>`;
  }).join("") : '<div class="card empty">未连接服务器 — 去设置页添加</div>';
  // 节点卡片
  $("#node-cards").innerHTML = nodes.length ? nodes.map(n => {
    const online = n.status === "online";
    const cls = online ? "" : " node-offline";
    const disk = (n.disk_total > 0)
      ? `<div class="diskbar"><div class="fill ${n.disk_pct > 90 ? "hot" : n.disk_pct > 75 ? "warn" : ""}" style="width:${Math.min(100, n.disk_pct || 0).toFixed(0)}%"></div></div>
         <div class="node-kv"><span>磁盘 ${fmtSize(n.disk_used)} / ${fmtSize(n.disk_total)} (${(n.disk_pct || 0).toFixed(0)}%)</span></div>`
      : "";
    const ping = n.ping_ms > 0 ? n.ping_ms + " ms" : "—";
    const tags = [n.is_local ? "本机" : "", n.region || "", n.mode && n.mode !== "both" ? (n.mode === "upload_only" ? "仅上传" : n.mode === "download_only" ? "仅下载" : n.mode) : ""]
      .filter(Boolean).map(t => `<span class="pill" style="padding:1px 8px">${esc(t)}</span>`).join(" ");
    return `<div class="node-card${cls}">
      <div class="node-head"><span class="dot ${online ? "ok-dot" : ""}" style="${online ? "" : "background:var(--danger)"}"></span>
        <span class="node-name">${esc(n.name || n.addr)}</span>${tags ? "<span>" + tags + "</span>" : ""}</div>
      <div class="node-kv"><span>${esc(n.addr)}</span><span>延迟 ${ping}</span><span>负载 ${n.load}</span></div>
      ${disk}</div>`;
  }).join("") : '<div class="card empty">集群未启用或没有节点</div>';
}
$("#btn-cluster-files").addEventListener("click", () => { showView("lib"); refreshLibrary(libPath); });
$("#cluster-refresh").addEventListener("click", () => refreshCluster(true));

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

// ---- 外观: 主题 + 背景图 (v0.11.0; v0.13 毛玻璃令牌适配) ----
// 主题: default/light/black 走 CSS 变量块; custom 用 JS 由 RGB 派生整套
// 配色 (文字深浅随背景亮度自动翻转), 不依赖 color-mix 等新特性。
const THEME_VARS = ["--bg", "--surface", "--surface-2", "--surface-3",
  "--surface-base", "--surface-2-base", "--surface-3-base",
  "--glass-bg", "--glass-border", "--panel-solid",
  "--border", "--text", "--text-2", "--muted", "--track"];

function applyTheme(mode, rgbStr) {
  const root = document.documentElement;
  // 清 html 与 body 两处的内联变量 (图片取色配色内联在 body 上)
  THEME_VARS.forEach(v => { root.style.removeProperty(v); document.body.style.removeProperty(v); });
  mode = mode || "default";
  curTheme = mode; curThemeRGB = rgbStr || "";
  document.body.dataset.theme = mode;
  if (mode === "custom") {
    const parts = (rgbStr || "").split(",").map(s => parseInt(s, 10));
    if (parts.length === 3 && parts.every(n => Number.isFinite(n) && n >= 0 && n <= 255)) {
      applyCustomRGB(parts[0], parts[1], parts[2]);
    }
  }
  // 背景图活跃时, 图片取色的反差配色最后落地 (文字可读性 > 主题配色)
  if (document.body.classList.contains("has-bg") && lastImgPal) {
    applyImagePalette(lastImgPal);
  }
  const swatch = $("#rgb-swatch");
  if (swatch) {
    const r = $("#rgb-r"), g = $("#rgb-g"), b = $("#rgb-b");
    swatch.style.background = `rgb(${+r.value || 0},${+g.value || 0},${+b.value || 0})`;
  }
}

// ---- 背景图取色反差适配 (v0.14.7) ----
// 图片由 Go 侧转 base64 内联, 这里用 canvas 像素采样算平均色 → 派生整套
// 反差配色 (暗图配浅字/亮图配深字), 全内嵌无外部依赖。
let lastImgPal = null;   // 当前背景图的分析结果 {r,g,b}
let curTheme = "default", curThemeRGB = "";

function analyzeImage(dataURL, cb) {
  const img = new Image();
  img.onload = () => {
    try {
      const n = 48;
      const c = document.createElement("canvas");
      c.width = n; c.height = n;
      const ctx = c.getContext("2d", { willReadFrequently: true });
      ctx.drawImage(img, 0, 0, n, n);
      const d = ctx.getImageData(0, 0, n, n).data;
      let r = 0, g = 0, b = 0, count = 0;
      for (let i = 0; i < d.length; i += 4) {
        if (d[i + 3] < 16) continue;
        r += d[i]; g += d[i + 1]; b += d[i + 2]; count++;
      }
      cb(count ? { r: Math.round(r / count), g: Math.round(g / count), b: Math.round(b / count) } : null);
    } catch (e) { cb(null); }
  };
  img.onerror = () => cb(null);
  img.src = dataURL;
}

function recDimFromPal(p) {
  // 推荐暗化: 按图片平均亮度给个起点 (用户随时可调)
  const lum = (0.2126 * p.r + 0.7152 * p.g + 0.0722 * p.b) / 255;
  if (lum > 0.62) return 30;
  if (lum < 0.35) return 35;
  return 45;
}

// applyImagePalette: 把图片平均色派生的反差配色内联到 <body> ——
// applyImagePalette: 背景图亮度 → 面板不透明度自适应 (v0.14.9)。
// 文字颜色永远跟主题走 (浅色主题=白面板深字, 暗色主题=暗面板浅字) ——
// 按图片均色派生文字在"中间亮度/明暗混合"的图上必然翻车 (实测)。
// 这里只调面板的 alpha: 合成亮度 = α*面板基色 + (1-α)*压暗后的壁纸亮度,
// 解出让合成亮度落进主题文字可读区间的最小 α, 壁纸在安全范围内尽量透出。
function applyImagePalette(p) {
  const cs = getComputedStyle(document.body);
  const m = (cs.getPropertyValue("--surface-base") || "").match(/rgba?\(([^)]+)\)/);
  let br = 255, bg = 255, bb = 255;
  if (m) {
    const parts = m[1].split(",").map(s => parseFloat(s));
    if (parts.length >= 3) { br = parts[0]; bg = parts[1]; bb = parts[2]; }
  }
  const baseLum = 0.2126 * br + 0.7152 * bg + 0.0722 * bb;
  const imgLum = 0.2126 * p.r + 0.7152 * p.g + 0.0722 * p.b;
  const eff = imgLum * (1 - curDim / 100); // 暗化层压过后的壁纸亮度
  let a;
  if (baseLum > 128) {
    // 亮面板 (深字): 合成亮度需 ≥ 215
    a = (215 - eff) / (baseLum - eff);
  } else {
    // 暗面板 (浅字): 合成亮度需 ≤ 75
    a = eff > 75 ? (eff - 75) / (eff - baseLum) : 0.62;
  }
  if (!isFinite(a) || a < 0.62) a = 0.62;
  if (a > 0.95) a = 0.95;
  const root = document.body;
  const rgba = (alpha) => `rgba(${Math.round(br)},${Math.round(bg)},${Math.round(bb)},${alpha.toFixed(2)})`;
  const setPair = (name, alpha) => {
    root.style.setProperty(name, rgba(alpha));
    root.style.setProperty(name + "-base", rgba(alpha));
  };
  setPair("--surface", a);
  setPair("--surface-2", Math.min(0.97, a + 0.06));
  setPair("--surface-3", Math.min(0.98, a + 0.12));
  root.style.setProperty("--glass-bg", rgba(Math.max(0.55, a - 0.08)));
}

// mix: 线性混合两通道; light 背景往黑里混文字, dark 背景往白里混。
function mixC(c, to, t) { return Math.round(c + (to - c) * t); }
function applyCustomRGB(r, g, b) {
  const root = document.documentElement;
  const light = (0.2126 * r + 0.7152 * g + 0.0722 * b) > 140;
  const to = light ? 0 : 255; // 文字/描边混合目标: 亮背景→黑, 暗背景→白
  root.style.setProperty("--bg", `rgb(${r},${g},${b})`);
  // 生效值与 base 值成对设置 (has-bg 的透明化派生引用 base)
  const set = (name, t) => {
    const v = `rgb(${mixC(r, to, t)},${mixC(g, to, t)},${mixC(b, to, t)})`;
    root.style.setProperty(name, v);
    root.style.setProperty(name + "-base", v);
    return v;
  };
  if (light) {
    // 亮背景: 卡片往白提亮, 文字往黑压深
    set("--surface", -0.75); set("--surface-2", -0.62); set("--surface-3", -0.5);
    set("--border", -0.22); set("--text", 0.86); set("--text-2", 0.68); set("--muted", 0.5); set("--track", -0.12);
    root.style.setProperty("--panel-solid", "rgba(255,255,255,.97)");
    root.style.setProperty("--glass-bg", `rgba(${mixC(r, to, -0.9)},${mixC(g, to, -0.9)},${mixC(b, to, -0.9)},.66)`);
    root.style.setProperty("--glass-border", "rgba(13,20,40,.12)");
  } else {
    set("--surface", 0.07); set("--surface-2", 0.11); set("--surface-3", 0.16);
    set("--border", 0.2); set("--text", 0.88); set("--text-2", 0.72); set("--muted", 0.54); set("--track", 0.13);
    const sr = set("--surface", 0.07); // 拿到派生面板色
    root.style.setProperty("--panel-solid", sr.replace("rgb(", "rgba(").replace(")", ",.97)"));
    root.style.setProperty("--glass-bg", `rgba(${mixC(r, 255, 0.07)},${mixC(g, 255, 0.07)},${mixC(b, 255, 0.07)},.55)`);
    root.style.setProperty("--glass-border", "rgba(255,255,255,.08)");
  }
}

async function applyBackground(bgPath, dim) {
  const layer = $("#bg-layer");
  document.body.classList.toggle("has-bg", !!bgPath);
  $("#row-bgdim").hidden = !bgPath;
  $("#btn-bg-clear").hidden = !bgPath;
  $("#bg-desc").textContent = bgPath ? bgPath : "未设置 — 选择本地图片作为应用壁纸";
  if (!bgPath) {
    layer.style.backgroundImage = "";
    lastImgPal = null;
    applyTheme(curTheme, curThemeRGB); // 无图 → 还原主题配色
    return;
  }
  try {
    const dataURL = await App.BGImageData();
    layer.style.backgroundImage = dataURL ? `url("${dataURL}")` : "";
    if (dataURL) {
      analyzeImage(dataURL, p => {
        lastImgPal = p;
        if (p) applyImagePalette(p); // 取色反差: 文字/描边/面板按图片均色派生 (内联 body, 压过主题)
        setBGDim(dim);
      });
    }
  } catch (e) { layer.style.backgroundImage = ""; }
  setBGDim(dim);
}
let curDim = 45;
function setBGDim(dim) {
  const d = Math.max(0, Math.min(90, dim | 0));
  curDim = d;
  const slider = $("#set-bgdim");
  if (slider && document.activeElement !== slider) slider.value = String(d);
  $("#bg-layer").style.boxShadow = `inset 0 0 0 9999px rgba(0,0,0,${(d / 100).toFixed(2)})`;
  // 暗化改变壁纸有效亮度 → 面板透明度联动重算
  if (document.body.classList.contains("has-bg") && lastImgPal) applyImagePalette(lastImgPal);
}

// 设置控件绑定 (外观区)
const themeEl = $("#set-theme");
themeEl.addEventListener("change", async () => {
  const mode = themeEl.value;
  $("#row-rgb").hidden = mode !== "custom";
  try {
    await App.SetTheme(mode);
    applyTheme(mode, (await App.Settings()).theme_rgb);
    toast("主题已切换");
  } catch (err) { toast("保存失败: " + err); }
});
["rgb-r", "rgb-g", "rgb-b"].forEach(id => {
  $("#" + id).addEventListener("change", async () => {
    const r = Math.max(0, Math.min(255, +$("#rgb-r").value || 0));
    const g = Math.max(0, Math.min(255, +$("#rgb-g").value || 0));
    const b = Math.max(0, Math.min(255, +$("#rgb-b").value || 0));
    $("#rgb-r").value = r; $("#rgb-g").value = g; $("#rgb-b").value = b;
    $("#rgb-swatch").style.background = `rgb(${r},${g},${b})`;
    try {
      await App.SetThemeRGB(`${r},${g},${b}`);
      applyTheme("custom", `${r},${g},${b}`);
    } catch (err) { toast("保存失败: " + err); }
  });
});
$("#btn-bg-pick").addEventListener("click", async () => {
  try {
    const path = await App.PickBGImage();
    if (!path) return;
    const st = await App.Settings();
    let dim = st.bg_dim || 0;
    if (!dim) {
      // 首次设壁纸: 分析图片亮度, 自动推荐暗化起点
      const dataURL = await App.BGImageData();
      const p = await new Promise(res => analyzeImage(dataURL, res));
      dim = p ? recDimFromPal(p) : 45;
      await App.SetBGDim(dim);
    }
    await applyBackground(path, dim);
    toast("背景已设置 · 已按图片颜色自动适配文字对比度");
  } catch (err) { toast("设置失败: " + err); }
});
$("#btn-bg-clear").addEventListener("click", async () => {
  try {
    await App.ClearBGImage();
    await applyBackground("", 0);
    toast("背景已清除");
  } catch (err) { toast("清除失败: " + err); }
});
$("#set-bgdim").addEventListener("input", async function () {
  setBGDim(+this.value);
  clearTimeout(window.__bgdimT);
  window.__bgdimT = setTimeout(async () => {
    try { await App.SetBGDim(+this.value); } catch (e) {}
  }, 350);
});

// ---- 设置 ----
function renderSettings() {
  const servers = session.servers || [];
  // v0.36.1: 服务器行头像化 —— 昵称 || URL + 探测状态 (身份来自 srvProfiles)
  $("#set-servers").innerHTML = servers.length
    ? servers.map((s, i) => {
        const p = srvProfiles[s.url];
        const nick = p && p.nickname ? esc(p.nickname) + " · " : "";
        const bad = p && p.ok === false ? ' · <span style="color:var(--warn)">探测失败 (服务端可能离线)</span>' : "";
        return `<div class="setrow"><div style="display:flex;align-items:center;gap:10px;min-width:0">
       ${srvAvatarHTML(s.url, s.user || "", "srv-ava-sm")}
       <div style="min-width:0"><div class="lab">${nick}${esc(s.url)}</div><div class="desc">账号 ${esc(s.user || "")} · 会话 7 天${bad}</div></div></div>
       <button class="btn" type="button" data-disc="${esc(s.url)}">断开</button></div>`;
      }).join("")
    : '<div class="empty">未连接服务器 — 下面的表单可添加 AFD 服务器</div>';
  $$("#set-servers [data-disc]").forEach(b => b.addEventListener("click", async () => {
    // v0.37.7: 断开失败要如实报 —— 原来 catch 吞掉错误、且无条件播报「已断开」,
    // 用户以为已经断开 (凭据其实还在服务端) 而安心走开
    b.disabled = true;
    try {
      await App.Disconnect(b.dataset.disc);
      session = await App.Session();
      applyMode();
      toast("已断开该服务器");
    } catch (e) {
      toast("断开失败: " + String(e && e.message || e));
    } finally {
      b.disabled = false;
    }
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
// 速度上限 / 关闭按钮行为 / 下载完成后动作: select 走通用绑定
bindSetting("#set-speed", (v) => App.SetSpeedLimitMBps(parseInt(v, 10) || 0));
bindSetting("#set-close", (v) => App.SetCloseAction(v));
bindSetting("#set-afterdone", (v) => App.SetAfterDone(v));
// v0.26.0 文件库行内按钮显隐 + 双击动作 (改完立刻重绘文件库)
const libBtnSel = $("#set-libbtn"), dblSel = $("#set-dblclick");
if (libBtnSel) libBtnSel.addEventListener("change", async () => {
  libInlineBtns = libBtnSel.value || "all";
  try { await App.SetLibInlineButtons(libInlineBtns); toast("已保存"); renderLibrary(); }
  catch (err) { toast("保存失败: " + err); }
});
if (dblSel) dblSel.addEventListener("change", async () => {
  dblClickAct = dblSel.value || "open";
  try { await App.SetDblClickAction(dblClickAct); toast("已保存"); }
  catch (err) { toast("保存失败: " + err); }
});
// 计划限速 (v0.18.0): textarea 手动「应用」保存 (避免半截输入即存)
const schedEl = $("#set-speed-sched"), schedBtn = $("#btn-speed-sched");
if (schedBtn) schedBtn.addEventListener("click", async () => {
  try {
    const n = await App.SetSpeedSchedule(schedEl.value);
    toast(n > 0 ? `计划限速已应用 (${n} 条规则)` : "没有可识别的规则 — 已回落全局限速");
    refreshSchedNow();
  } catch (err) { toast("保存失败: " + err); }
});
// v0.23.0 设置绑定: 重试/分类/代理/站点库/导入导出
function bindV23Settings() {
  const rm = $("#set-retrymax"), ac = $("#set-autocat"), px = $("#set-proxy");
  if (rm) rm.addEventListener("change", async () => { try { await App.SetAutoRetryMax(parseInt(rm.value, 10) || 0); toast("已保存"); } catch (e) { toast("失败: " + friendlyErr(e)); } });
  if (ac) ac.addEventListener("change", async () => { try { await App.SetAutoCategory(ac.checked); toast(ac.checked ? "分类归档已开启 (对新任务生效)" : "分类归档已关闭"); } catch (e) { toast("失败: " + friendlyErr(e)); } });
  if (px && !px.dataset.bound) {
    px.dataset.bound = "1";
    $("#btn-proxy-save").addEventListener("click", async () => {
      try { await App.SetProxyURL(px.value.trim()); toast("代理已保存 (重启客户端后生效)"); } catch (e) { toast("失败: " + friendlyErr(e)); }
    });
  }
  const sb = $("#btn-siteauth-save");
  if (sb && !sb.dataset.bound) {
    sb.dataset.bound = "1";
    sb.addEventListener("click", async () => {
      let host = $("#siteauth-host").value.trim(), hd = $("#siteauth-headers").value.trim();
      if (!host || !hd) { toast("host 与请求头都要填"); return; }
      // v0.31.0: 带 scheme 自动剥掉 — 匹配端比较的是 u.Host (永不含 scheme),
      // 带协议保存会"看似成功"但永不匹配 (防盗链站点全部 403)
      host = host.replace(/^https?:\/\//i, "").replace(/\/+$/, "");
      // v0.37.7: 必须是裸 host (域名[:端口]) —— 填成 example.com/api 或带路径时,
      // 匹配端按 u.Host 比对永远匹配不上, 保存却"成功" → 该站下载全部 403,
      // 用户查不出原因 (跟之前「带 scheme」的坑一模一样)
      if (!/^[A-Za-z0-9._-]+(:\d{1,5})?$/.test(host)) {
        toast("host 格式不对: 只填域名或 域名:端口 (不要带路径/协议/末尾斜杠)");
        return;
      }
      try { await App.SetSiteAuth(host, hd); toast("站点认证已保存 (新任务自动带)"); $("#siteauth-host").value = ""; $("#siteauth-headers").value = ""; renderSiteAuths(); } catch (e) { toast("失败: " + friendlyErr(e)); }
    });
    $("#siteauth-list").addEventListener("click", async (e) => {
      const b = e.target.closest("[data-sadel]");
      if (b) { try { await App.RemoveSiteAuth(b.dataset.sadel); renderSiteAuths(); } catch (err) { toast("失败: " + friendlyErr(err)); } }
    });
    $("#btn-tasks-export").addEventListener("click", async () => {
      try { const p = await App.ExportTasksDialog(); if (p) toast("已导出: " + p); } catch (e) { toast("导出失败: " + friendlyErr(e)); }
    });
    const ub = $("#btn-update-check");
    if (ub && !ub.dataset.bound) {
      ub.dataset.bound = "1";
      ub.addEventListener("click", async () => {
        const info = $("#update-info");
        info.textContent = "检查中…";
        ub.disabled = true;
        try {
          const r = await App.CheckUpdate();
          if (!r.has_update) { info.textContent = "已是最新版本 (" + r.current + ")"; return; }
          info.textContent = "发现新版 " + r.latest + " — 下载中…";
          // v0.37.4: 进度显示 (25MB+ 的包不给进度用户只能干等)
          updateProgress.downloaded = 0;
          updateProgress.total = r.size || 0;
          updateProgress.t0 = Date.now();
          updateProgress.downloading = true;
          const p = await App.DownloadUpdate(r.asset_url);
          updateProgress.downloading = false;
          // v0.37.3: 下载即验签, 之后点「重启升级」自动完成替换 —— 不用手动改名文件
          info.textContent = "已下载并验签通过 (" + r.latest + ") — 点「重启升级」自动安装";
          toast("更新已下载并验签通过, 点「重启升级」完成安装");
          showUpdateRebootBtn(r.latest);
        } catch (e) {
          updateProgress.downloading = false;
          // v0.37.6: 分开报「检查失败」与「下载失败」—— 原来一律说"检查失败",
          // 但多数时候检查是成功的、是下载挂了, 文案误导人以为是网络查询问题
          const msg = String(e && e.message || e);
          if (msg.indexOf("下载") >= 0 || msg.indexOf("验签") >= 0 || msg.indexOf("签名") >= 0) {
            info.textContent = "下载失败: " + msg + " — 可再点一次重试";
          } else {
            info.textContent = "检查失败: " + msg;
          }
        } finally {
          ub.disabled = false;
        }
      });
    }

    // 重启升级按钮 (下载成功后出现): 退出客户端 → 替换器把新版换上去 → 自动拉起
    const rb = $("#btn-update-reboot");
    if (rb && !rb.dataset.bound) {
      rb.dataset.bound = "1";
      rb.addEventListener("click", async () => {
        const info = $("#update-info");
        info.textContent = "正在重启升级…";
        rb.disabled = true;
        try {
          await App.RestartWithUpdate();
        } catch (e) {
          info.textContent = "重启升级失败: " + e;
          rb.disabled = false;
        }
      });
    }

    $("#btn-tasks-import").addEventListener("click", async () => {
      try {
        const n = await App.ImportTasksDialog();
        if (n < 0) return;                 // 用户取消了文件对话框 —— 不提示
        if (n > 0) { toast("已导入 " + n + " 个任务 (暂停态, 点继续开始)"); pollTasks(); }
        else { toast("没有新任务 (全部已存在或条目无效)"); }
      } catch (e) { toast("导入失败: " + friendlyErr(e)); }
    });
  }
}
async function renderSiteAuths() {
  const el = $("#siteauth-list");
  if (!el) return;
  let items = [];
  try { items = await App.SiteAuths() || []; } catch (e) {}
  el.innerHTML = items.map(sa => `
    <div style="display:flex;gap:8px;align-items:center;padding:4px 0;font-size:11.5px">
      <b>${esc(sa.host)}</b>
      <span style="color:var(--muted);flex:1;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${esc(Object.keys(sa.headers || {}).map(k => k + ": " + sa.headers[k]).join(" · "))}</span>
      <button class="btn" data-sadel="${esc(sa.host)}" style="padding:1px 8px;font-size:10px">删除</button>
    </div>`).join("") || '<div style="color:var(--muted);font-size:11.5px">还没有站点 — 防盗链直链的 Referer/UA/Cookie 存这里, 新任务自动带</div>';
}
function refreshSchedNow() {
  App.Settings().then(st => {
    const el = $("#speed-sched-now");
    if (el) el.textContent = st.speed_schedule
      ? `当前生效: ${st.speed_now > 0 ? st.speed_now + " MB/s" : "不限"} (计划限速接管中)`
      : "";
  });
}
// 锁定入口节点 / 监视剪贴板: checkbox 走 change + checked (非 value), 单独绑。
const pinEl = $("#set-pin");
if (pinEl) pinEl.addEventListener("change", async () => {
  try { await App.SetPinEntry(pinEl.checked); toast(pinEl.checked ? "已锁定入口节点 (只影响新建任务)" : "已取消锁定入口节点"); }
  catch (err) { toast("保存失败: " + err); }
});
const clipEl = $("#set-clipboard");
if (clipEl) clipEl.addEventListener("change", async () => {
  try {
    await App.SetClipboardMonitor(clipEl.checked);
    toast(clipEl.checked ? "已开启剪贴板监视 — 复制链接即可添加下载" : "已关闭剪贴板监视");
  } catch (err) { toast("保存失败: " + err); }
});
// 下载前确认 / 重名文件策略 (v0.12)
const confirmSw = $("#set-confirm");
if (confirmSw) confirmSw.addEventListener("change", async () => {
  try {
    await App.SetConfirmDownload(confirmSw.checked);
    toast(confirmSw.checked ? "新建任务将先探测确认" : "已跳过下载前确认, 粘贴即下载");
  } catch (err) { toast("保存失败: " + err); }
});
bindSetting("#set-conflict", (v) => App.SetConflictPolicy(v));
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
let lastStatus = {}; // 任务状态快照 → 用于"下载完成"提示
// v0.23.0: 失败通知去重 (速度曲线已于 v0.26.1 改为纯文本速度显示)
const errorNotified = new Set();
async function pollTasks() {
  if (pollBusy) return;
  pollBusy = true;
  try {
    // v0.35.5: 轮询挂起保护 —— TaskStates 一次挂死 pollBusy 永真, 任务
    // 列表静默冻结; 15s 兜底放行 (Go 绑定正常毫秒级)。
    tasks = await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error("TaskStates 超时")), 15000);
      App.TaskStates().then(v => { clearTimeout(timer); resolve(v); }, e2 => { clearTimeout(timer); reject(e2); });
    });
    pollFailN = 0;
    renderList();
    if (curView === "detail") renderDetail();
    if (curView === "batch") renderBatchDlStat(); // v0.35.3: 批量页迷你状态条跟随
    // 状态跃迁 → 完成提示 (只提示"变成完成"的那一次)
    const seenNow = new Set();
    tasks.forEach(t => {
      seenNow.add(t.id);
      const prev = lastStatus[t.id];
      if (prev && prev !== "done" && t.status === "done") {
        toast("「" + t.name + "」下载完成");
        notify("下载完成", t.name + " 已保存到 " + t.path);
      }
      lastStatus[t.id] = t.status;
    });
    // v0.34.0: 修剪已删除任务的残留键 (长期高频建/删缓慢积累)
    for (const k of Object.keys(lastStatus)) {
      if (!seenNow.has(k)) delete lastStatus[k];
    }
    // v0.35.5: 失败通知去重键同上修剪 (lastStatus 修了, 这里漏了)
    for (const k of [...errorNotified]) {
      if (!seenNow.has(k)) errorNotified.delete(k);
    }
    // 失败通知 (只提示"变成失败"的那一次)
    for (const t of tasks) {
      if (t.status === "error" && !errorNotified.has(t.id)) {
        errorNotified.add(t.id);
        notify("下载失败: " + (t.name || ""), (t.error || "").slice(0, 120));
      }
    }
  } catch (e) {
    // v0.35.5: 连续失败给可见提示 (旧版空 catch 完全静默)
    if (++pollFailN % 5 === 0) toast("任务状态刷新失败 (" + pollFailN + " 次), 稍后自动重试");
  }
  pollBusy = false;
}

// ---- 行内操作 ----
document.body.addEventListener("click", async (e) => {
  const b = e.target.closest("[data-act]");
  if (b) {
    const id = b.dataset.id;
    if (b.dataset.act === "pause") { App.PauseTask(id); }
    if (b.dataset.act === "resume") { App.ResumeTask(id); }
    if (b.dataset.act === "remove") {
      // v0.28.2: 统一确认框 + "同时删除文件"勾选 (默认勾上) —— 删不删文件
      // 由用户勾选决定, 不再按任务状态硬编码
      // v0.35.1: 已完成的任务默认**不勾** (成品有价值, 删记录即可); 未完成
      // 的默认勾 (IDM 同款: 取消任务 = 连半截文件一起清)。
      const t = tasks.find(x => x.id === id);
      const name = t ? t.name : "";
      askDeleteConfirm(
        `将移除任务${name ? `「${name}」` : ""}。`,
        (delFile) => {
          // v0.35.5: 等结果再报 (对齐批量路径) —— RemoveEx 先移记录再删文件,
          // 失败 = 文件占用删不掉, 如实提示而不是假成功。
          App.RemoveTask(id, delFile).then(() => {
            toast(delFile ? "已删除任务及文件" : "已移除任务记录 (文件保留)");
            pollTasks();
          }).catch(e => {
            pollTasks();
            toast(`已移除任务记录 · 文件删除失败: ${String(e).slice(0, 60)}`);
          });
        },
        "⚠ 此操作不可恢复 — 移除后任务的下载进度/断点将丢失",
        true,
        { defaultFileChk: !(t && t.status === "done") });
    }
    if (b.dataset.act === "up") { App.MoveTask(id, -1); setTimeout(pollTasks, 60); }
    if (b.dataset.act === "down") { App.MoveTask(id, +1); setTimeout(pollTasks, 60); }
      if (b.dataset.act === "zipview") {
    // v0.25.0: ZIP 内容预览
    try {
      const items = await App.ZipPreview(b.dataset.path);
      const MAX_SHOWN = 1200; // v0.31.0: 大压缩包几万条目一次性 innerHTML 卡死 UI
      const shown = items.slice(0, MAX_SHOWN);
      const rows = shown.map(z => `<div style="display:flex;gap:8px;padding:4px 8px;border-bottom:1px solid var(--border);font-size:12px">
        <span style="flex:1;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;direction:ltr">${esc(z.name)}</span>
        <span style="color:var(--muted);flex:none">${fmtSize(z.size)}</span></div>`).join("") +
        (items.length > MAX_SHOWN ? `<div style="padding:8px;text-align:center;color:var(--muted);font-size:12px">仅显示前 ${MAX_SHOWN} 项 (共 ${items.length} 项)</div>` : "");
      showToastDialog("ZIP 内容 (" + items.length + " 个条目)", rows || "空压缩包");
    } catch (err) { toast("预览失败: " + err); }
    return;
  }
  if (b.dataset.act === "nodeblock") {
      // v0.19.0: 任务级禁用/启用供流节点 (data-blocked = 当前状态, 取反)
      const host = b.dataset.host || "";
      const blocked = b.dataset.blocked === "1";
      App.SetTaskNodeBlocked(id, host, !blocked)
        .then(() => { toast(blocked ? "节点已恢复供流" : "节点已禁用 (即时生效)"); pollTasks(); })
        .catch(err => toast("操作失败: " + err));
    }
    if (b.dataset.act === "opendir") {
      // 打开所在目录 (取文件所在目录, 不是文件本身)
      const p = b.dataset.path || "";
      const dir = p.replace(/[\\/][^\\/]*$/, "") || p;
      App.OpenDir(dir).catch(err => toast("打开目录失败: " + err));
    }
    if (b.dataset.act === "openfile") {
      App.OpenPath(b.dataset.path).then(() => toast("已打开文件")).catch(err => toast("打开失败: " + err));
    }
    return; // 别把点击按钮也当成打开详情
  }
  // 勾选框自己吃掉点击 (change 事件处理选中), 别当成"打开详情"
  if (e.target.closest("#dl-list .dl-chk")) return;
  // 任务卡片: 普通 = 详情; Ctrl/⌘ = 加入多选; Shift = 范围多选 (v0.12)
  const open = e.target.closest("#dl-list [data-open]");
  if (open) {
    const id = open.dataset.open;
    if (e.ctrlKey || e.metaKey) {
      if (selectedIds.has(id)) selectedIds.delete(id); else selectedIds.add(id);
      selAnchor = id;
      applyTaskSelection();
      return;
    }
    if (e.shiftKey) {
      const vis = visibleTasks().map(t => t.id);
      const a = vis.indexOf(selAnchor !== null ? selAnchor : id);
      const bidx = vis.indexOf(id);
      if (a >= 0 && bidx >= 0) {
        vis.slice(Math.min(a, bidx), Math.max(a, bidx) + 1).forEach(x => selectedIds.add(x));
        applyTaskSelection();
      }
      return;
    }
    if (selectedIds.size) { clearTaskSelection(); return; }
    openDetail(id);
  }
});

// 任务卡片右键菜单 (v0.12)
document.addEventListener("contextmenu", (e) => {
  const card = e.target.closest("#dl-list [data-open]");
  if (!card) {
    // 文件库行的右键菜单由自己的处理器接管 —— 别把刚弹出的菜单关掉
    if (!e.target.closest("tr[data-lib-row]")) hideCtxMenu();
    return;
  }
  e.preventDefault();
  const id = card.dataset.open;
  if (!selectedIds.has(id)) { selectedIds.clear(); selectedIds.add(id); applyTaskSelection(); }
  showCtxMenu(e.clientX, e.clientY, Array.from(selectedIds));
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
  // v0.35.0: 交互绑定独立于 Settings() IPC —— 那一次调用失败不再让整页控件失灵
  try { bindV23Settings(); } catch (e) {}
  try {
    const st = await App.Settings();
    if (st) {
      saveDir = st.download_dir || saveDir;
      defaultDir = saveDir;
      renderSaveDir();
      const c = $("#set-conns"), ch = $("#set-chunk"), pin = $("#set-pin");
      const sp = $("#set-speed"), cl = $("#set-close"), clip = $("#set-clipboard"), ad = $("#set-afterdone");
      const cf = $("#set-confirm"), cpol = $("#set-conflict");
      const th = $("#set-theme");
      if (c) c.value = String(st.max_concurrent || 0);
      if (ch) ch.value = String(st.chunk_mb || 8);
      if (pin) pin.checked = !!st.pin_entry;
      if (sp) sp.value = String(st.speed_limit_mbps || 0);
      if (schedEl) schedEl.value = st.speed_schedule || "";
      const rm = $("#set-retrymax"), ac = $("#set-autocat"), px = $("#set-proxy");
      if (rm) rm.value = String(st.auto_retry_max ?? 3);
      if (ac) ac.checked = !!st.auto_category;
      if (px) px.value = st.proxy_url || "";
      renderSiteAuths();
      refreshSchedNow();
      if (cl) cl.value = st.close_action || "ask";
      if (clip) clip.checked = !!st.clipboard_monitor;
      if (ad) ad.value = st.after_done || "";
      if (cf) cf.checked = st.confirm_download !== false;
      if (cpol) cpol.value = st.conflict_policy || "auto-rename";
      // v0.26.0 文件库行内按钮/双击动作: 回显 + 记住到内存 (渲染时要读)
      libInlineBtns = st.lib_inline_buttons === "none" ? "none" : "all";
      dblClickAct = st.dblclick_action || "open";
      if (libBtnSel) libBtnSel.value = libInlineBtns;
      if (dblSel) dblSel.value = dblClickAct;
      if (th) {
        th.value = st.theme || "default";
        $("#row-rgb").hidden = th.value !== "custom";
        const rgb = (st.theme_rgb || "").split(",");
        if (rgb.length === 3) {
          $("#rgb-r").value = rgb[0]; $("#rgb-g").value = rgb[1]; $("#rgb-b").value = rgb[2];
          $("#rgb-swatch").style.background = `rgb(${rgb[0]},${rgb[1]},${rgb[2]})`;
        }
      }
      applyTheme(st.theme, st.theme_rgb);
      await applyBackground(st.bg_image, st.bg_dim);
    }
  } catch (e) {}
  try {
    const remembered = await App.RememberedURL();
    if (remembered) { window.__rememberedURL = remembered; $("#srv-base").value = remembered; }
  } catch (e) {}
  applyMode();
  renderList();
  renderSettings();
  if (session.mode === "cluster") { await refreshLibrary(libPath); }
  let clusterTick = 0;
  setInterval(async () => {
    await pollTasks();
    // 集群页可见时 10s 轮询节点状态 (gossip 心跳粒度)
    if (curView === "cluster" && session.mode === "cluster" && (++clusterTick % 16 === 0)) {
      refreshCluster();
    }
    // 401 → 会话过期 → 弹登录页 (轮询兜底; 事件路径见 onSessionExpired)
    try {
      const expired = await App.Unauthorized();
      if (expired) onSessionExpired();
    } catch (e) {}
  }, 600);
})();

// v0.36.1: 服务器身份 60s 巡回 (引擎 30s 缓存兜底, 实际重探 ≤每 30s 一轮;
// 昵称/头像/在线状态变化后 文件库 chip / 设置页行 / 集群页卡片自动跟随)
setInterval(async () => {
  await refreshSrvProfiles();
  if (curView === "set") renderSettings();
  if (curView === "lib") renderLibrary();
}, 60000);

// ---- v0.36.3: 命令行下载请求 (IDM 同款 /d /p /f /a /n) ----
// 交付路径: 首实例启动 = frontend:ready 后 Go 发 "cli:add";
// 第二实例 = IPC 转发到首实例 → 实时 "cli:add"。
function handleCliRequest(req) {
  if (!req || !Array.isArray(req.urls) || !req.urls.length) return;
  // v0.37.0: 磁力链接已支持 — 与普通链接同路 (静默直接建任务 / 非静默
  // 走确认框与批量页)。
  const usable = req.urls;
  if (req.silent) {
    // /a 或 /n: 免确认直接建任务 (不唤窗, 托盘后台添加 —— IDM 同款)
    (async () => {
      let okN = 0;
      for (const u of usable) {
        try {
          if (u.startsWith("magnet:")) {
            await App.StartMagnet(u, usable.length === 1 ? (req.name || "") : "", req.dir || "", 8);
          } else {
            await App.StartURLAsAdvanced(u, usable.length === 1 ? (req.name || "") : "", req.dir || "", 8, "", "", "");
          }
          okN++;
        } catch (e) {
          toast("命令行添加失败: " + String(e).slice(0, 80));
        }
      }
      if (okN) {
        await pollTasks();
        if (curView === "dl") renderList();
        toast("已从命令行添加 " + okN + " 个任务");
      }
    })();
    return;
  }
  // 非静默: 唤窗 + 走既有确认框 (单链接, 带探测) / 批量页 (多链接)
  showView("dl");
  if (req.dir) { saveDir = req.dir; } // /p 目录作为当前生效目录预填
  if (usable.length === 1) {
    openConfirm(usable);
  } else {
    openBatch(usable);
  }
}
window.runtime?.EventsOn?.("cli:add", (req) => handleCliRequest(req));
// 前端就绪信号 → 首实例启动携带的命令行请求此刻下发 (Go 侧 startup 监听)
window.runtime?.EventsEmit?.("frontend:ready");

// v0.35.5: session:expired 事件式处理 (Go 侧每次会话只发一次) —— 与轮询
// 兜底同一语义, 谁先到谁生效; session:login/logout 死事件已删 (调用方
// 直接拿 Login/Logout 返回值刷新界面)。
function onSessionExpired() {
  if (session.mode !== "cluster") return; // 已处理过 / 本就未登录
  session = { mode: "empty" };
  applyMode();
  toast("服务器会话已过期, 请在设置里重新连接");
}
window.runtime?.EventsOn?.("session:expired", onSessionExpired);

// v0.37.4: 更新下载进度 (Go 侧 DownloadUpdate 的回调经此事件上报)
window.runtime?.EventsOn?.("update:progress", (d) => {
  if (!d || typeof d.downloaded !== "number") return;
  updateProgress.downloaded = d.downloaded;
  if (d.total) updateProgress.total = d.total;
  const info = $("#update-info");
  // 下载完成后的文案由点击处负责改写, 这里只更新下载中的部分
  if (info && updateProgress.downloading) {
    info.textContent = fmtUpdateProgress();
  }
});

// ---- v0.36.0: 窗口尺寸/位置记忆 (IDM 同款) ----
// Wails 无窗口移动/缩放事件 → 3s 巡回检测, 有变才写 localStorage; 启动时
// 恢复 (尺寸/坐标做屏幕越界防御, 最大化状态不记 —— 解除最大化后会重新记)。
(function initWindowMemory() {
  const KEY = "afd-win-geom";
  let last = ""; // 上次写入的几何值 —— 没变就不重复写 (localStorage 是同步阻塞的)
  function remember() {
    try {
      const rt = window.runtime;
      if (!rt || !rt.WindowGetSize) return;
      Promise.resolve(rt.WindowGetSize()).then((size) => {
        const posP = rt.WindowGetPosition ? Promise.resolve(rt.WindowGetPosition()).catch(() => null) : Promise.resolve(null);
        const maxP = rt.WindowIsMaximised ? Promise.resolve(rt.WindowIsMaximised()).catch(() => false) : Promise.resolve(false);
        return Promise.all([size, posP, maxP]);
      }).then(([size, pos, maxed]) => {
        if (!size || maxed) return;
        const geo = {
          w: Math.round(size.w || size.width || 0), h: Math.round(size.h || size.height || 0),
          x: pos ? Math.round(pos.x) : null, y: pos ? Math.round(pos.y) : null,
        };
        // v0.37.6: 几何没变就不写 —— 每 3 秒一次同步写 localStorage 纯属浪费
        const sig = JSON.stringify(geo);
        if (sig === last) return;
        last = sig;
        localStorage.setItem(KEY, sig);
      }).catch(() => {});
    } catch (e) {}
  }
  function restore() {
    try {
      const raw = localStorage.getItem(KEY);
      if (!raw) return;
      const g = JSON.parse(raw);
      const rt = window.runtime;
      if (!rt || !g) return;
      const W = window.screen ? (window.screen.width || 0) : 0;
      const H = window.screen ? (window.screen.height || 0) : 0;
      const wOk = g.w >= 420 && g.h >= 300 && (!W || g.w <= W + 80) && (!H || g.h <= H + 80);
      if (!wOk) return;
      if (rt.WindowSetSize) rt.WindowSetSize(g.w, g.h);
      if (g.x !== null && g.y !== null && rt.WindowSetPosition) {
        const onScreen = !W || (g.x > -W + 100 && g.x < W - 100 && g.y > -H + 60 && g.y < H - 60);
        if (onScreen) rt.WindowSetPosition(g.x, g.y);
      }
    } catch (e) {}
  }
  restore();
  setInterval(remember, 3000);
})();

// ---- 下载历史页 (v0.20.0): done 任务归档, 新的在前 ----
async function renderHist() {
  let items = [];
  try { items = await App.History() || []; } catch (e) {}
  const list = $("#hist-list"), empty = $("#hist-empty");
  if (!list) return;
  empty.hidden = items.length > 0;
  list.innerHTML = items.map(h => {
    const time = (h.finished_at || "").replace("T", " ").slice(0, 16);
    const sha = h.sha256 ? `<div class="contrib" style="font-family:Consolas,monospace;font-size:11px">${esc(h.sha256.slice(0, 32))}…
      <button class="btn" data-hcopy="${esc(h.sha256)}" style="padding:1px 7px;font-size:10px">复制</button>
      ${h.verify === "ok" ? '<span style="color:var(--ok)">✓ 已校验</span>' : h.verify === "mismatch" ? '<span style="color:var(--danger)">✗ 校验不符</span>' : ""}</div>` : "";
    return `<div class="histrow" style="padding:10px var(--sp-3);border-bottom:1px solid var(--border)">
      <div style="display:flex;gap:8px;align-items:center">
        <b style="flex:1;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${esc(h.name)}</b>
        <span style="color:var(--muted);font-size:11.5px">${fmtSize(h.size)}${h.avg_speed > 0 ? " · 均 " + h.avg_speed.toFixed(1) + " MB/s" : ""}${h.elapsed_sec > 0 ? " · " + fmtEta(h.elapsed_sec) : ""}</span>
        <span style="color:var(--muted);font-size:11.5px">${time}</span>
        <button class="btn" data-hopen="${esc(h.path)}" style="padding:2px 8px;font-size:11px">打开文件</button>
        <button class="ibtn" data-hdel="${esc(h.id)}" title="删除此记录">${ico("trash")}</button>
      </div>
      <div style="display:flex;gap:8px;align-items:center;margin-top:3px">
        <span style="color:var(--muted);font-size:11px">${esc(h.proto || "")}</span>
        <span class="contrib" style="flex:1;font-size:11px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="${esc((h.source_urls || []).join("\n"))}">${esc((h.source_urls || [])[0] || "")}</span>
      </div>
      ${sha}</div>`;
  }).join("");
}

document.body.addEventListener("click", (e) => {
  const cp = e.target.closest("[data-hcopy]");
  if (cp) { copyText(cp.dataset.hcopy); return; } // v0.34.0: copyText 自带 toast 与 fallback (旧版假成功)
  const op = e.target.closest("[data-hopen]");
  if (op) { App.OpenPath(op.dataset.hopen).catch(err => toast("打开失败: " + err)); return; }
  const del = e.target.closest("[data-hdel]");
  if (del) { App.RemoveHistoryItem(del.dataset.hdel).then(() => renderHist()); return; }
  if (e.target.closest("#btn-hist-clear")) {
    // v0.34.0: 破坏性操作确认 (家规) —— 旧版单击全清不可恢复
    askDeleteConfirm(
      "将清空全部下载历史记录 (磁盘文件不受影响)。",
      () => { App.ClearHistory(); renderHist(); toast("历史已清空"); },
      "此操作不可恢复",
      false);
  }
});

// ---- 调度面板 (v0.22.0, IDM Scheduler 同级入口): 定时任务 + 计划限速 ----
async function renderSched() {
  // 队列管理区
  try {
    const qs = await App.Queues() || [];
    $("#sched-q-cnt").textContent = qs.length + " 个";
    $("#sched-queues").innerHTML = qs.map(q => `
      <div style="display:flex;gap:8px;align-items:center;padding:4px 6px;border-bottom:1px solid var(--border);font-size:12px">
        <b style="width:120px">${esc(q.name)}</b>
        <span style="color:var(--muted);flex:1">${tasks.filter(t => (t.queue || "main") === q.name && t.status !== "done").length} 个任务</span>
        <label style="color:var(--muted);font-size:11px">并发 <input class="tinput" data-qlimit="${esc(q.name)}" value="${q.max_concurrent || 0}" style="width:64px;height:26px;padding:0 6px"></label>
        ${q.name === "main" ? '<span class="pill">默认</span>' : '<button class="btn" data-qdel="${esc(q.name)}" style="padding:1px 8px;font-size:10px">删除</button>'}
      </div>`).join("");
    // 队列调度规则区 (v0.37.0, IDM Scheduler 队列语义): main + 自定义队列
    // 每队列一行 = 启用勾选 + 起止时刻 (type=time) + 保存; 已有规则可清除。
    // 到点由引擎巡回自动恢复/暂停整队列 (窗口内自动继续 / 窗口外自动暂停)。
    const qsch = (App.QueueSchedules ? await App.QueueSchedules() : null) || [];
    $("#qs-count").textContent = qsch.filter(r => r.enabled).length + " 条生效";
    const ruleOf = n => qsch.find(r => r.name === n);
    const qnames = ["main", ...qs.filter(q => q.name && q.name !== "main").map(q => q.name)];
    $("#qs-rules").innerHTML = qnames.map(n => {
      const r = ruleOf(n) || {};
      return `
      <div style="display:flex;gap:8px;align-items:center;padding:4px 6px;border-bottom:1px solid var(--border);font-size:12px">
        <b style="width:110px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${esc(n)}</b>
        <label style="display:flex;align-items:center;gap:4px;color:var(--muted);font-size:11px;flex:none;cursor:pointer"><input type="checkbox" data-qsenabled="${esc(n)}" ${r.enabled ? "checked" : ""} style="accent-color:var(--brand);cursor:pointer">启用</label>
        <input type="time" class="tinput qs-time" data-qsstart="${esc(n)}" value="${esc(r.start || "")}">
        <span style="color:var(--muted);flex:none">→</span>
        <input type="time" class="tinput qs-time" data-qsstop="${esc(n)}" value="${esc(r.stop || "")}">
        <button class="btn" data-qssave="${esc(n)}" style="padding:1px 8px;font-size:10px;flex:none">保存</button>
        ${ruleOf(n) ? `<button class="btn" data-qsdel="${esc(n)}" style="padding:1px 8px;font-size:10px;flex:none">清除</button>` : ""}
      </div>`;
    }).join("");
  } catch (e) {
    // v0.37.7: 加载失败要明示 —— 原来 catch 吞掉, 队列区保持旧内容或空白,
    // 用户以为自己的队列被删了/系统出 bug, 去设置里乱改一通
    $("#sched-q-cnt").textContent = "加载失败";
    $("#sched-queues").innerHTML = `<div class="empty">队列读取失败: ${esc(String(e && e.message || e))}</div>`;
    toast("队列加载失败, 请重试");
  }
  const sched = tasks.filter(t => t.status === "scheduled");
  $("#sched-tasks-cnt").textContent = sched.length + " 个";
  $("#sched-tasks").innerHTML = sched.map(t => `
    <div style="display:flex;gap:8px;align-items:center;padding:6px 8px;border-bottom:1px solid var(--border)">
      <b style="flex:1;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${esc(t.name)}</b>
      <span style="color:var(--warn);font-size:11.5px;flex:none">⏰ ${esc(t.start_at || "")}</span>
      <span style="color:var(--muted);font-size:11px;flex:none">${fmtSize(t.size)}</span>
      <button class="btn" data-sched-now="${t.id}" style="padding:2px 8px;font-size:11px">立即开始</button>
      <button class="btn" data-sched-cancel="${t.id}" style="padding:2px 8px;font-size:11px">取消定时</button>
    </div>`).join("") || '<div style="padding:14px;text-align:center;color:var(--muted);font-size:12px">没有定时任务 — 新建任务的高级区里可设定时开始</div>';
  // 计划限速: 从设置拉当前规则与生效值
  try {
    const st = await App.Settings();
    if (document.activeElement !== $("#sched-speed")) $("#sched-speed").value = st.speed_schedule || "";
    $("#sched-speed-now").textContent = st.speed_schedule
      ? `生效: ${st.speed_now > 0 ? st.speed_now + " MB/s" : "不限"}` : "未配置 (走全局限速)";
  } catch (e) {}
}
function openSched() {
  $("#sched-dlg").hidden = false;
  renderSched();
}
$("#btn-sched").addEventListener("click", openSched);
$("#sched-close").addEventListener("click", () => { $("#sched-dlg").hidden = true; });
$("#sched-tasks").addEventListener("click", async (e) => {
  const now = e.target.closest("[data-sched-now]");
  if (now) { try { await App.ResumeTask(now.dataset.schedNow); toast("已立即开始"); await pollTasks(); renderSched(); } catch (err) { toast("失败: " + friendlyErr(err)); } return; }
  const cancel = e.target.closest("[data-sched-cancel]");
  if (cancel) { try { await App.CancelTaskSchedule(cancel.dataset.schedCancel); toast("已取消定时 (任务回到暂停)"); await pollTasks(); renderSched(); } catch (err) { toast("失败: " + friendlyErr(err)); } }
});
$("#sched-queues").addEventListener("change", async (e) => {
  const inp = e.target.closest("[data-qlimit]");
  if (!inp) return;
  // v0.37.7: 负数要归零 —— 引擎把 <=0 当"不限", 原来填 -5 会原样存进去,
  // 界面显示 -5 而实际是不限流, 用户以为限了速
  let n = parseInt(inp.value, 10);
  if (!isFinite(n) || n < 0) n = 0;
  try {
    await App.SetQueueLimit(inp.dataset.qlimit, n);
    toast(n > 0 ? ("队列并发已更新 (" + n + ")") : "队列并发已更新 (不限)");
    renderSched();
  } catch (err) { toast("失败: " + friendlyErr(err)); }
});
$("#sched-queues").addEventListener("click", async (e) => {
  const b = e.target.closest("[data-qdel]");
  if (!b) return;
  try { await App.RemoveQueue(b.dataset.qdel); toast("队列已删除 (任务回主队列)"); renderSched(); } catch (err) { toast("失败: " + friendlyErr(err)); }
});
$("#sched-q-add").addEventListener("click", async () => {
  const name = $("#sched-q-name").value.trim();
  if (!name) { toast("填队列名"); return; }
  // v0.37.9: 队列名校验 —— 名字会直接显示在每个任务上, 空格/超长/特殊字符
  // 都会让列表难看, 极端情况还会撑破布局
  if (name.length > 32) { toast("队列名太长 (最多 32 个字)"); return; }
  if (/[\/\\:*?"<>|]/.test(name)) { toast("队列名不能含 / \\ : * ? \" < > | 这些字符"); return; }
  // v0.37.9: 并发数负数归零 —— 引擎把 <=0 当"不限", 原来填 -5 会原样存进去,
  // 界面显示 -5 实际不限流 (同「修改队列并发」那处)
  let limit = parseInt($("#sched-q-limit").value, 10);
  if (!isFinite(limit) || limit < 0) limit = 0;
  try {
    await App.AddQueue(name, limit);
    toast(limit > 0 ? ("队列已添加 (并发 " + limit + ")") : "队列已添加 (不限并发)");
    $("#sched-q-name").value = "";
    renderSched();
  } catch (err) { toast("失败: " + friendlyErr(err)); }
});
// 队列调度规则: 保存 / 清除 (v0.37.0) —— 启停时刻 "HH:MM" 由 <input type=time>
// 原生给出; 起止任一为空视为没填 (不静默当规则删)。
$("#qs-rules").addEventListener("click", async (e) => {
  const save = e.target.closest("[data-qssave]");
  if (save) {
    const name = save.dataset.qssave;
    const row = save.closest("div");
    const start = row.querySelector("[data-qsstart]").value;
    const stop = row.querySelector("[data-qsstop]").value;
    const enabled = row.querySelector("[data-qsenabled]").checked;
    if (!start || !stop) { toast("起止时刻都要填 (HH:MM)"); return; }
    try {
      await App.SetQueueSchedule({ name, start, stop, enabled });
      toast(enabled ? `队列调度已启用: ${name} ${start}-${stop} (窗口内自动继续 / 窗口外自动暂停)` : `队列调度已保存 (未启用): ${name}`);
      renderSched();
    } catch (err) { toast("保存失败: " + err); }
    return;
  }
  const del = e.target.closest("[data-qsdel]");
  if (del) {
    try { await App.RemoveQueueSchedule(del.dataset.qsdel); toast("队列调度已清除 (恢复手动管理)"); renderSched(); }
    catch (err) { toast("清除失败: " + err); }
  }
});
$("#sched-speed-apply").addEventListener("click", async () => {
  try {
    const n = await App.SetSpeedSchedule($("#sched-speed").value);
    toast(n > 0 ? `计划限速已应用 (${n} 条规则)` : "没有可识别的规则 — 已回落全局限速");
    renderSched();
  } catch (err) { toast("保存失败: " + err); }
});
// 徽章: scheduled 任务数常显在工具栏按钮上 (一眼可见有几件定时活)
function updateSchedBadge() {
  const n = tasks.filter(t => t.status === "scheduled").length;
  const b = $("#sched-cnt");
  if (b) { b.textContent = String(n); b.hidden = n === 0; }
}
