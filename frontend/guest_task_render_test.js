// frontend/guest_task_render_test.js — 前端渲染契约测试 (游客模式 + 文件库 + 设置)。
//
// 目的: 断言
//   1. 游客直链任务的详情里**没有**集群节点语义 (无「供流中」/ SZ / HK);
//   2. 集群任务显示各来源的分段明细;
//   3. 单源任务的进度条用的是有颜色的 seg (one) —— 透明进度条 = 看起来没在下载;
//   4. 任务卡片可打开详情 (data-open 有点击处理器);
//   5. 文件库支持子目录 (面包屑 + 打开按钮) 与同名多源;
//   6. 设置页的并发数/分段大小是真实控件, 下载目录可更改;
//   7. 死控件已清理 (开始方式下拉)。
// 跑法: node frontend/guest_task_render_test.js

const fs = require("fs");
const path = require("path");
const html = fs.readFileSync(path.join(__dirname, "dist", "index.html"), "utf8");
const appjs = fs.readFileSync(path.join(__dirname, "dist", "app.js"), "utf8");
const css = fs.readFileSync(path.join(__dirname, "dist", "style.css"), "utf8");
// wails 2.17.1 已知坑: 新增 Go 绑定方法不重新生成 wailsjs shim —— 手工补的
// 必须真实存在 (App.js 运行时按方法名动态解析, 缺 shim = 前端调用直接报错)。
const wailsjs =
  fs.readFileSync(path.join(__dirname, "dist", "wailsjs", "go", "main", "App.js"), "utf8") +
  fs.readFileSync(path.join(__dirname, "dist", "wailsjs", "go", "main", "App.d.ts"), "utf8") +
  fs.readFileSync(path.join(__dirname, "dist", "wailsjs", "go", "models.ts"), "utf8");

// ---- 最小 DOM stub: 记录 innerHTML, 记录 querySelector 命中 ----
const store = {};
function mkEl(tag) {
  const e = {
    tag, children: [], style: {}, dataset: {}, value: "",
    hidden: false, _html: "", _text: "",
    classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
    appendChild(c) {
      const i = this.children.indexOf(c);
      if (i >= 0) this.children.splice(i, 1);
      this.children.push(c);
      return c;
    },
    removeChild(c) {
      const i = this.children.indexOf(c);
      if (i >= 0) this.children.splice(i, 1);
      return c;
    },
    get firstElementChild() { return this.children[0] || null; },
    get childElementCount() { return this.children.length; },
    querySelector() { return mkEl("div"); },
    querySelectorAll() { return []; },
    addEventListener() {}, closest() { return null; },
    getAttribute() { return ""; }, setAttribute() {},
    click() {}, remove() {}, focus() {},
    get firstChild() { return null; }, lastChild: null, childNodes: [],
  };
  // innerHTML / textContent 联动 — esc() 依赖: 建元素 → 设 textContent → 取 innerHTML
  Object.defineProperty(e, "outerHTML", {
    get() {
      const inner = e.children.length
        ? e.children.map((c) => c.outerHTML).join("")
        : e._html;
      return "<" + e.tag + ">" + inner + "</" + e.tag + ">";
    },
  });
  Object.defineProperty(e, "innerHTML", {
    get() {
      if (e.children.length) return e.children.map((c) => c.outerHTML).join("");
      return e._html;
    },
    // 任务卡模板 (data-open=任务 id) 不做真解析, 只把 key 摘到 dataset 上 ——
    // renderList 的 keyed 差分靠 dataset.open 认卡 (真浏览器里是解析出的子元素带)。
    set(v) {
      e._html = String(v); e.children.length = 0;
      const m = e._html.match(/\bdata-open="([^"]*)"/);
      if (m) e.dataset.open = m[1];
    },
  });
  Object.defineProperty(e, "textContent", {
    get() { return e._text; },
    set(v) { e._text = String(v); e._html = String(v); },
  });
  return e;
}
function el(id) {
  if (!store[id]) {
    store[id] = mkEl("div");
  }
  return store[id];
}

global.document = {
  getElementById: (id) => el(id),
  querySelector: (sel) => {
    const id = sel.replace(/^#/, "");
    return el(id);
  },
  querySelectorAll: (sel) => {
    // 侧栏 navbtn / dtab / sbtn 集合: 交给调用方按需
    return el("__all_" + sel).children;
  },
  createElement: (t) => mkEl(t),
  createTextNode: (t) => ({ textContent: t }),
  addEventListener() {},
  body: mkEl("body"),
};
global.navigator = { clipboard: { writeText: () => Promise.resolve() } };
global.window = global;
global.lucide = { createIcons() {} };
// app.js 顶部取 const App = window.go.main.App
global.go = { main: { App: null } };

// ---- App stub: 游客模式 ----
const LIBRARY = {
  path: "",
  truncated: false,
  total: 2,
  entries: [
    { name: "sub", path: "sub", size: 0, is_dir: true, mod_time: "11-02 10:00",
      sources: [{ server: "SZ", url: "https://sz" }] },
    { name: "movie.mp4", path: "movie.mp4", size: 4096, is_dir: false, mod_time: "11-02 10:00",
      sources: [{ server: "SZ", url: "https://sz" }, { server: "HK", url: "https://hk" }] },
  ],
};
const App = {
  Version: async () => "v0.6.0",
  DefaultDir: async () => "E:\\Download",
  Settings: async () => ({ download_dir: "E:\\Download", max_concurrent: 0, chunk_mb: 8 }),
  Session: async () => ({ mode: "empty" }),
  Unauthorized: async () => false,
  RememberedURL: async () => "",
  Login: async () => ({ mode: "cluster" }),
  Logout: async () => {},
  ListFiles: async () => [],
  FileLibrary: async (p) => Object.assign({}, LIBRARY, { path: p || "" }),
  History: async () => [],
  ClusterNodes: async () => [],
  ServerCards: async () => [],
  ServerCardsRefresh: async () => [],
  StartTask: async () => "t1",
  StartURL: async () => "u1",
  StartMultiTask: async () => "u1",
  BuildMultiSourceTask: async () => "u1",
  TaskStates: async () => [],
  TaskDetail: async (id) => { const t = (global.__tasks || []).find(x => x.id === id) || {}; return { id, logs: t.logs || [], chunks: t.chunks || [] }; },
  PauseTask() {}, ResumeTask() {}, RemoveTask() {},
  QueueSchedules: async () => [], SetQueueSchedule: async () => {}, RemoveQueueSchedule: async () => {},
  Disconnect: async () => {},
  ChooseDir: async () => "",
  SetDownloadDir: async () => {},
  SetMaxConcurrent: async () => {},
  SetChunkMB: async () => {},
  SetLibInlineButtons: async () => {},
  SetDblClickAction: async () => {},
};
global.App = App;
global.go.main.App = App;

// 载入 app.js (它会立即跑 init)
new Function(appjs)();

// 等待 init 完成
setTimeout(() => {
  // 注入一个游客直链任务 + 一个集群任务, 然后直接调用内部渲染
  const appjs2 = appjs.replace(
    /\(async function init\(\) \{[\s\S]*?\)\(\);/,
    "(function(){ global.__T = null; global.__renderDetail = renderDetail; global.__openDetail = openDetail; global.__setTasks = (t) => { tasks = t; global.__tasks = t; }; global.__setDetailExtra = (v) => { detailExtra = v; }; global.__setTab = (t) => { curTab = t; }; global.__taskRow = taskRow; global.__renderList = renderList; global.__fmtEta = fmtEta; global.__renderSettings = renderSettings; global.__refreshLibrary = refreshLibrary; global.__setSession = (s) => { session = s; }; global.__renderLibrary = renderLibrary; global.__setLibFiles = (f) => { libFiles = f; }; global.__setLibLocalFiles = (f) => { libLocalFiles = f; }; global.__setLibQuery = (q) => { libQuery = q; }; global.__cycleLibSort = cycleLibSort; global.__getLibSort = () => libSort; global.__setLibHist = (m) => { libHist = m; }; global.__setLibInlineBtns = (v) => { libInlineBtns = v; }; global.__setDblClickAct = (v) => { dblClickAct = v; }; global.__libHistKey = libHistKey; global.__srcStatsOf = srcStatsOf; })();"
  );
  new Function(appjs2)();

  const guestTask = {
    id: "u1", proto: "HTTP 直链", name: "ubuntu-24.04.iso", size: 3 * 1024 * 1024,
    done: 1.5 * 1024 * 1024, speed: 2.4, conns: 4, status: "down",
    source: "http://127.0.0.1:8899/ubuntu-24.04.iso",
    per_node: [{ label: "127.0.0.1", bytes: 1.5 * 1024 * 1024, segs: 2 }],
    chunks: [],
  };
  const clusterTask = {
    id: "t1", proto: "多源下载", name: "movie.mp4", size: 2.34 * 1024 * 1024 * 1024,
    done: 1.4 * 1024 * 1024 * 1024, speed: 6.4, conns: 8, status: "down",
    source: "",
    per_node: [
      { label: "SZ", bytes: 861 * 1024 * 1024, segs: 39 },
      { label: "HK", bytes: 569 * 1024 * 1024, segs: 26 },
    ],
    chunks: [],
  };

  let fail = 0;
  const check = (cond, msg) => { console.log((cond ? "PASS " : "FAIL ") + msg); if (!cond) fail++; };

  // --- 游客任务 (来源信息并入概览, v0.13.2) ---
  global.__setTasks([guestTask]);
  global.__openDetail("u1");
  global.__setTab("ov");
  global.__renderDetail();
  const g = el("dt-ov")._html;
  check(g.includes("127.0.0.1"), "游客任务概览显示下载来源主机");
  check(!g.includes("供流中"), "游客任务不含「供流中」");
  check(!g.includes("节点进度"), "游客任务不含「节点进度」表头");
  check(!g.includes("SZ") && !g.includes("HK"), "游客任务不含 SZ/HK");

  // --- 集群任务 ---
  global.__setTasks([clusterTask]);
  global.__openDetail("t1");
  global.__setTab("ov");
  global.__renderDetail();
  const c = el("dt-ov")._html;
  check(c.includes("SZ") && c.includes("HK"), "集群任务概览显示 SZ/HK 各自分段");
  check(c.includes('class="bar"'), "来源行带贡献占比小条 (v0.8.2 口径)");

  // --- 链接页签 ---
  global.__setTab("links");
  global.__renderDetail();
  const cl = el("dt-links")._html;
  check(!cl.includes("/api/files/download?name=") || cl.includes("服务器直链"), "链接页签渲染正常");

  // --- 进度条可见性 (v0.6.0 修: seg one/alt 之前没有颜色定义) ---
  const row = global.__taskRow(guestTask);
  check(row.includes('class="seg one"'), "单源任务进度条用 seg one");
  check(css.includes(".bar .seg.one"), "CSS 定义了 .bar .seg.one (进度条可见)");
  check(css.includes(".sw.one"), "CSS 定义了 .sw.one (图例色块可见)");
  check(css.includes(".blk.one"), "CSS 定义了 .blk.one (分块格可见)");

  // --- 任务卡片可打开详情 ---
  check(row.includes('data-open="u1"'), "任务卡片带 data-open");
  check(appjs.includes('closest("#dl-list [data-open]")'), "app.js 有 data-open 点击处理器");

  // --- 下载任务批量选择 (v0.26.1): 勾选框 + 全选 + 删除所选 + 框选 ---
  check(row.includes('class="dl-chk"') && row.includes('data-id="u1"'), "任务卡带勾选框 (dl-chk)");
  check(html.includes('id="dl-selall"') && html.includes('id="dl-delbatch"'), "下载页工具栏有全选框与删除所选按钮");
  check(appjs.includes('id === "dl-selall"'), "app.js 接线下载页全选 (visibleTasks 范围)");
  check(appjs.includes('$("#dl-delbatch")'), "app.js 接线删除所选 (确认后循环 RemoveTask)");
  check(appjs.includes("Promise.allSettled(sel.map(t => App.RemoveTask"), "右键删除等结果再报 (allSettled, v0.35.5)");
  check(appjs.includes("已移除任务记录 · 文件删除失败"), "卡片删除失败如实提示 (v0.35.5)");
  check(appjs.includes("updateDlBatchUI"), "app.js 有下载页批量按钮状态同步");
  check(appjs.includes('attachRubberBand($("#dl-list")'), "下载任务列表挂了橡皮筋框选");
  check(appjs.includes("dataset.libKey || dataset.open") || appjs.includes("dataset.libKey || tr.dataset.open"), "框选行键兼容任务卡 (data-open)");
  check(appjs.includes('curView === "dl"'), "Ctrl+A 支持下载页 (全选可见任务)");
  check(appjs.includes('closest("#dl-list .dl-chk")'), "点勾选框不触发打开详情");
  check(appjs.includes("warnText"), "删除确认弹窗警告文案可按语义替换 (任务删除 ≠ 文件删除)");
  check(/let\s+pollBusy\s*=/.test(appjs), "app.js 声明 pollBusy (漏声明则 pollTasks 抛错, 任务列表不刷新)");

  // --- 排队态 ---
  const queued = Object.assign({}, guestTask, { status: "queued" });
  const qrow = global.__taskRow(queued);
  check(qrow.includes("排队中"), "排队中的任务显示「排队中」");

  // --- 源健康度 (v0.7.0) ---
  const sickTask = {
    id: "t2", proto: "多源下载", name: "movie2.mp4", size: 2 << 20,
    done: 1 << 20, speed: 3.0, conns: 4, status: "down", source: "",
    per_node: [{ label: "SZ", bytes: 1 << 20, segs: 3 }],
    health: [
      { label: "SZ", bytes: 1 << 20, segs: 3, fails: 0, down: false },
      { label: "HK", bytes: 0, segs: 0, fails: 4, down: true },
    ],
    chunks: [],
  };
  global.__setTasks([sickTask]);
  global.__openDetail("t2");
  global.__setTab("ov");
  global.__renderDetail();
  const h = el("dt-ov")._html;
  check(h.includes("已停用"), "停用的源显示「已停用」");
  check(h.includes("降级中") || h.includes("已停用"), "失败过的源有降级标记");

  // --- 概览页: 打开所在目录 ---
  global.__setTab("ov");
  global.__renderDetail();
  const ov = el("dt-ov")._html;
  check(ov.includes('data-act="opendir"'), "概览页有「打开目录」按钮");
  check(appjs.includes("App.OpenDir"), "app.js 调用 App.OpenDir");

  // --- 分块网格上限 (自适应拆段后段数可能上千) ---
  const manyChunks = { id: "t3", proto: "多源下载", name: "big.bin", size: 1 << 30, done: 0, speed: 0, conns: 4, status: "down", per_node: [], chunks: [] };
  for (let i = 0; i < 3000; i++) manyChunks.chunks.push({ start: i * 1024, end: i * 1024 + 1023, done: i < 100, by: "" });
  global.__setTasks([manyChunks]);
  global.__openDetail("t3");
  global.__setDetailExtra({ id: "t3", logs: [], chunks: manyChunks.chunks }); // v0.35.0: openDetail 会重置, 种子须在其后
  global.__setTab("blocks");
  global.__renderDetail();
  const bl = el("dt-blocks")._html;
  check(bl.includes("仅显示前 1200 块"), "超量分段时提示只渲染前 1200 块");
  check((bl.match(/class="blk/g) || []).length <= 1200, "分块网格渲染量有上限");

  // --- 文件库 (子目录 + 多源合并) ---
  global.__setSession({ mode: "cluster", servers: [{ url: "https://sz", user: "u" }, { url: "https://hk", user: "u" }] });
  global.__refreshLibrary("").then(() => {
    const lb = el("lib-body")._html;
    check(lb.includes("movie.mp4"), "文件库列出文件");
    check(lb.includes('data-lib-dl="movie.mp4"'), "未下载文件有下载按钮");
    check(lb.includes(">多源下载<"), "未下载文件按钮文案为「多源下载」");
    check(lb.includes("srv-chip") && lb.includes(">SZ<") && lb.includes(">HK<"), "同名文件在两台服务器上 → 两个服务器身份 chip (v0.36.1)");
    check(lb.includes("data-lib-open=\"sub\""), "目录条目有打开按钮");
    const crumbs = el("lib-crumbs")._html;
    check(crumbs.includes("下载根"), "面包屑含下载根");
    check(html.includes("lib-crumbs"), "index.html 含面包屑容器");

    // --- 文件库搜索 (v0.8.0) ---
    check(html.includes('id="lib-search"'), "文件库有搜索框");
    global.__setLibFiles([
      { name: "ubuntu.iso", path: "ubuntu.iso", size: 10, is_dir: false, sources: [] },
      { name: "movie.mp4", path: "movie.mp4", size: 20, is_dir: false, sources: [] },
    ]);
    global.__setLibQuery("movie");
    global.__renderLibrary();
    const filtered = el("lib-body")._html;
    check(filtered.includes("movie.mp4") && !filtered.includes("ubuntu.iso"), "搜索按文件名过滤");
    global.__setLibQuery("");
    global.__renderLibrary();
    const all = el("lib-body")._html;
    check(all.includes("ubuntu.iso") && all.includes("movie.mp4"), "清空搜索恢复全部");

    // --- 本地文件库: 打开文件夹 + 表格对齐 (v0.26.0 T2, R1/R2) ---
    global.__setLibLocalFiles([
      { name: "movie.mp4", path: "movie.mp4", local_path: "E:\\Download\\movie.mp4", size: 4096, mod_time: "11-02 10:00", downloaded: true, local_only: true },
    ]);
    global.__renderLibrary();
    const ltb = el("lib-local-body")._html;
    check(ltb.includes("打开文件夹"), "本地行有「打开文件夹」按钮");
    check(ltb.includes('data-lib-opendir="E:\\Download"'), "「打开文件夹」按钮带的是文件所在目录");
    check(ltb.includes('data-lib-openfile='), "本地行仍有「打开文件」按钮");
    check(appjs.includes("App.OpenDir"), "app.js 接线打开文件夹 (App.OpenDir)");
    check(html.includes("lib-tbl"), "文件库两张表都有对齐样式类 (lib-tbl)");
    check(css.includes(".lib-tbl") && css.includes("table-layout: fixed"), "文件库表格定宽列 (表头宽度即列宽)");
    check(css.includes(".lib-tbl") && css.includes("text-overflow: ellipsis"), "文件库名称列超长省略号");

    // --- 文件库表头排序 (v0.26.0 T3, R3): 三态循环 + 默认=完成顺序 ---
    const namesIn = (h, list) => list.slice().sort((x, y) => h.indexOf(x + "</td>") - h.indexOf(y + "</td>"));
    const SRV = [
      { name: "b.bin", path: "b.bin", size: 300, is_dir: false, mod_time: "2024-03-01 10:00", sources: [] },
      { name: "a.bin", path: "a.bin", size: 100, is_dir: false, mod_time: "2024-01-01 10:00", sources: [] },
      { name: "c.bin", path: "c.bin", size: 200, is_dir: false, mod_time: "2024-02-01 10:00", sources: [] },
      { name: "d-dir", path: "d-dir", size: 0, is_dir: true, mod_time: "", sources: [] },
    ];
    const SRVN = ["a.bin", "b.bin", "c.bin", "d-dir"];
    global.__setLibFiles(SRV);
    global.__renderLibrary();
    check(namesIn(el("lib-body")._html, SRVN).join(",") === "b.bin,a.bin,c.bin,d-dir", "默认顺序 = 服务器返回顺序 (不动)");
    global.__cycleLibSort("name");
    check(global.__getLibSort().key === "name" && global.__getLibSort().dir === 1, "第一次点表头 → 升序");
    check(namesIn(el("lib-body")._html, SRVN).join(",") === "a.bin,b.bin,c.bin,d-dir", "按名字 A→Z");
    global.__cycleLibSort("name");
    check(global.__getLibSort().dir === -1, "第二次点同一表头 → 降序");
    check(namesIn(el("lib-body")._html, SRVN).join(",") === "d-dir,c.bin,b.bin,a.bin", "按名字 Z→A");
    global.__cycleLibSort("name");
    check(global.__getLibSort().key === null, "第三下回到默认顺序");
    check(namesIn(el("lib-body")._html, SRVN).join(",") === "b.bin,a.bin,c.bin,d-dir", "第三下回到服务器原序");
    global.__cycleLibSort("size");
    check(namesIn(el("lib-body")._html, SRVN).join(",") === "a.bin,c.bin,b.bin,d-dir", "按大小排序, 未知大小/目录排尾");
    global.__cycleLibSort("size");
    check(namesIn(el("lib-body")._html, SRVN).join(",") === "b.bin,c.bin,a.bin,d-dir", "按大小降序, 未知大小/目录仍固定排尾");
    global.__cycleLibSort("time");
    check(namesIn(el("lib-body")._html, SRVN).join(",") === "a.bin,c.bin,b.bin,d-dir", "按时间排序, 空时间排尾");
    global.__cycleLibSort("time");
    global.__cycleLibSort("time");
    check(global.__getLibSort().key === null, "时间表头同样三态循环回默认");

    // 本地层默认顺序 = 下载完成顺序 (历史里有完成时间的按先后; 外部放入的排后)
    global.__setLibLocalFiles([
      { name: "z.bin", path: "z.bin", local_path: "E:\\Download\\z.bin", size: 1, mod_time: "2024-01-01 10:00" },
      { name: "y.bin", path: "y.bin", local_path: "E:\\Download\\y.bin", size: 1, mod_time: "2024-02-01 10:00" },
      { name: "x.bin", path: "x.bin", local_path: "E:\\Download\\x.bin", size: 1, mod_time: "2024-03-01 10:00" },
    ]);
    const hm = new Map();
    hm.set(global.__libHistKey("E:\\Download\\y.bin"), { ts: 1000, entry: { path: "E:\\Download\\y.bin" } });
    hm.set(global.__libHistKey("E:\\Download\\z.bin"), { ts: 2000, entry: { path: "E:\\Download\\z.bin" } });
    global.__setLibHist(hm);
    global.__renderLibrary();
    check(namesIn(el("lib-local-body")._html, ["x.bin", "y.bin", "z.bin"]).join(",") === "y.bin,z.bin,x.bin",
      "本地层默认顺序 = 下载完成顺序 (外部放入的排后)");

    // --- 文件库右键菜单 (v0.26.0 T4, R4) ---
    check(ltb.includes('data-lib-row="loc"'), "本地行带右键归属标记 (data-lib-row)");
    check(appjs.includes("buildLibCtxMenu"), "app.js 有文件库右键菜单构造器");
    check(appjs.includes("contextmenu") && appjs.includes('tr[data-lib-row]'), "app.js 接管文件库行的右键");
    check(appjs.includes("打开方式"), "右键菜单有「打开方式…」项");
    check(appjs.includes("打开文件夹"), "右键菜单有「打开文件夹」项");
    check(appjs.includes("重命名"), "右键菜单有「重命名」项");
    check(appjs.includes("属性"), "右键菜单有「属性」项");
    check(appjs.includes("App.RenameLocalFile"), "app.js 接线改名 (App.RenameLocalFile)");
    check(appjs.includes("App.OpenWith"), "app.js 接线打开方式 (App.OpenWith)");
    check(appjs.includes("App.OpenDir"), "app.js 接线打开文件夹 (App.OpenDir)");
    check(appjs.includes("startInlineRename"), "改名走就地行内编辑");
    check(html.includes('id="prop-dlg"') && html.includes('id="prop-body"'), "有属性弹窗容器");
    check(appjs.includes("showFileProps"), "app.js 有属性弹窗渲染");

    // --- 重新下载 (v0.26.0 T5) ---
    check(appjs.includes("RebuildDownload"), "app.js 接线重新下载 (App.RebuildDownload)");
    check(appjs.includes("source_urls"), "重新下载的源地址来自历史记录");
    check(appjs.includes("没有下载来源记录"), "没有源地址时菜单项置灰并说明原因");
    check(appjs.includes("重新下载"), "右键菜单有「重新下载」项");
    check(appjs.includes("BuildMultiSourceTask"), "服务器层的重新下载走多源任务 (BuildMultiSourceTask)");

    // --- 行内按钮显隐 + 双击行为 (v0.26.0 T6, R5) ---
    check(html.includes('id="set-libbtn"'), "设置页有行内按钮显隐下拉");
    check(html.includes('id="set-dblclick"'), "设置页有双击动作下拉");
    check(appjs.includes("SetLibInlineButtons"), "app.js 接线行内按钮设置 (SetLibInlineButtons)");
    check(appjs.includes("SetDblClickAction"), "app.js 接线双击动作设置 (SetDblClickAction)");
    check(appjs.includes("dblclick"), "app.js 接管行双击");
    check(appjs.includes('libInlineBtns === "none"'), "行内按钮可整体隐藏");
    // none 模式: 行内只剩勾选框, 操作走右键/双击
    global.__setLibInlineBtns("none");
    global.__renderLibrary();
    const ltbNone = el("lib-local-body")._html;
    check(!ltbNone.includes("data-lib-openfile") && !ltbNone.includes("data-lib-opendir") && !ltbNone.includes("data-lib-delfile"),
      "none 模式: 本地行不再渲染行内按钮");
    check(ltbNone.includes("loc-chk"), "none 模式: 勾选框仍在");
    check(!el("lib-body")._html.includes("data-lib-delsrv"), "none 模式: 服务器行也不渲染行内按钮");
    global.__setLibInlineBtns("all");
    global.__renderLibrary();
    check(el("lib-local-body")._html.includes("data-lib-openfile"), "all 模式: 行内按钮恢复");

    // --- 滑动框选 (v0.26.0 T7, R6) ---
    check(appjs.includes("attachRubberBand"), "app.js 有橡皮筋选择实现");
    check(appjs.includes("rubber-band"), "app.js 画橡皮筋选框");
    check(css.includes(".rubber-band"), "橡皮筋选框有样式 (半透明 brand 色)");
    check(appjs.includes("setPointerCapture"), "框选用 pointer capture (拖出表格也不丢)");
    check(appjs.includes("getBoundingClientRect"), "框选按行的几何求交");
    check(appjs.includes("pointermove") && appjs.includes("pointerup"), "框选处理 pointermove/pointerup");
    check(html.includes('id="lib-local-tbl"') && html.includes('id="lib-srv-tbl"'), "两层表格各有 id (框选各自挂载)");
    check(appjs.includes("tr[data-lib-key]"), "框选按行 key 定位");
    check(appjs.includes("Ctrl+A") || (appjs.includes('"a"') && appjs.includes("libFocusLayer")), "Ctrl+A 全选当前层");
    check(appjs.includes("libSelWriter"), "框选结果写回选择集并同步勾选框");

    // --- 任务轮询互斥标志 (v0.23.0 误删声明 → 任务列表永不刷新) ---
    check(/let\s+pollBusy\s*=/.test(appjs), "app.js 声明 pollBusy (漏声明则 pollTasks 抛错, 任务列表不刷新)");

    // --- 速度显示纯文本化 (v0.26.1) ---
    check(html.includes('id="speed-now"') && html.includes('id="speed-now-text"'), "筛选行有纯文本速度显示 (#speed-now)");
    check(!html.includes("speed-chart") && !html.includes("speed-chart-card"), "速度曲线 canvas 已移除");
    check(!appjs.includes("drawSpeedChart") && !appjs.includes("speedHist"), "canvas 绘图代码已移除");
    check(!appjs.includes("峰值"), "「峰值」标注已移除");
    check(appjs.includes('$("#speed-now-text")'), "renderList 喂速度文本 (与标题栏徽章同源)");

    // --- 进度条同序同色 (v0.8.2 修的错位) + 按实际供数节点记账 (v0.8.4) ---
    // v0.8.4 起 per_node (实际供数节点, 引擎按 Label 字母序稳定输出) 是
    // 字节账的权威口径; health (配置源) 只按 label 匹配补健康徽标。
    // 条、图例必须都用同一份 srcStats, 否则名字会配上别的源的色块。
    const mismatchTask = {
      id: "t9", proto: "多源下载", name: "mismatch.mp4", size: 1000,
      done: 500, speed: 0, conns: 4, status: "down", source: "",
      per_node: [ // 字母序: aa(100) < bb(400)
        { label: "aa", bytes: 100, segs: 1 },
        { label: "bb", bytes: 400, segs: 4 },
      ],
      health: [ // 配置源: zz 只在 health (没直接出过力), aa 同时在两份里
        { label: "zz", bytes: 400, segs: 4, fails: 0, down: false },
        { label: "aa", bytes: 100, segs: 1, fails: 0, down: false },
      ],
      chunks: [],
    };
    const ss = global.__srcStatsOf(mismatchTask);
    check(ss[0].label === "aa" && ss[0].bytes === 100, "srcStatsOf 以 per_node 为字节账 (aa 在前)");
    check(ss.some(x => x.label === "bb" && x.discovered), "per_node 有 health 没有的节点 → 标记 discovered (302 调度节点)");
    check(ss.some(x => x.label === "zz" && x.bytes === 0), "health 有 per_node 没有的配置源 → 补 0 行保住健康徽标");
    check(ss.find(x => x.label === "aa") && ss.find(x => x.label === "aa").fails === 0, "label 同时在两份里 → health 徽标字段合入");
    global.__setTasks([mismatchTask]);
    global.__openDetail("t9");
    global.__setTab("ov");
    global.__renderDetail();
    const ovHtml131 = el("dt-ov")._html;
    // 第一段宽度应配 100/500, 第二段 400/500 —— 同序
    const segWidths = [...ovHtml131.matchAll(/style="width:([\d.]+)%"/g)].map(m => parseFloat(m[1]));
    const legendNames = [...ovHtml131.matchAll(/class="sw (sz|hk|one|alt)"><\/span>([^<]+) <b>/g)].map(m => m[2]);
    check(segWidths.length >= 2, "概览分段条有多段");
    if (segWidths.length >= 2 && legendNames.length >= 2) {
      check(segWidths[0] < segWidths[1], "贡献多的源分段更宽 (bb 400 > aa 100)");
      check(legendNames[0] === "aa", "图例第一项 = per_node 首行 (同序)");
    }
    check(appjs.includes("function srcStatsOf"), "taskRow/概览统一 srcStatsOf 口径");

    // --- v0.8.4: 302 调度节点的字节不再记到入口源 (真实集群场景) ---
    // SZ 是配置源 (health 有), HK 只出现在 per_node (面板 302 指过去的)。
    // 修复前: 全部字节记到 SZ 头上, UI 只显示一个节点。
    const redirectTask = {
      id: "t10", proto: "多源下载", name: "lib.mp4", size: 2342713011,
      done: 2342713011, speed: 0, conns: 6, status: "done", source: "",
      per_node: [
        { label: "afd.ll264a.xin", bytes: 1171356505, segs: 3 },
        { label: "afd.ll264a.xyz", bytes: 1171356506, segs: 3 },
      ],
      health: [
        { label: "afd.ll264a.xin", bytes: 2342713011, segs: 6, fails: 0, down: false },
      ],
      chunks: [],
    };
    const rs = global.__srcStatsOf(redirectTask);
    check(rs.length === 2, "SZ+HK 两个实际供数节点都显示");
    check(rs[0].label === "afd.ll264a.xin" && rs[0].bytes === 1171356505, "SZ 只算自己直吐的字节 (不再吞 HK 的)");
    check(rs[1].label === "afd.ll264a.xyz" && rs[1].discovered, "HK 标记为 302 调度节点");
    global.__setTasks([redirectTask]);
    global.__openDetail("t10");
    global.__setTab("ov");
    global.__renderDetail();
    const ovHtmlV1312 = el("dt-ov")._html;
    check(ovHtmlV1312.includes("afd.ll264a.xyz"), "概览来源行列出 302 节点 HK");
    check(ovHtmlV1312.includes("afd.ll264a.xin"), "概览来源行列出配置源 SZ");

    check(appjs.includes("rt.SendNotification"), "app.js 调用系统通知 API (Wails v2 SendNotification)");

    // --- 设置页 ---
    global.__renderSettings();
    const set = el("set-servers")._html;
    check(set.includes("https://sz"), "设置页列出已连接服务器");
    check(set.includes('data-disc="https://sz"'), "断开按钮带服务器地址 (按地址断开)");
    check(html.includes('id="set-conns"'), "设置页有同时下载任务数控件");
    check(html.includes('id="set-chunk"'), "设置页有分段大小控件");
    check(html.includes('id="set-pin"') && html.includes("锁定入口节点"), "设置页有锁定入口节点开关");
    check(appjs.includes("SetPinEntry"), "app.js 接线锁定入口节点 (SetPinEntry)");
    check(css.includes(".switch"), "锁定开关有滑块样式");
    check(html.includes('id="btn-speedtest"') && html.includes("节点测速"), "设置页有节点测速按钮");
    check(appjs.includes("SpeedTestAll"), "app.js 接线节点测速 (SpeedTestAll)");
    check(html.includes('id="btn-chgdir"'), "设置页有更改下载目录按钮");
    check(html.includes('id="dlg-chgdir"'), "新建对话框有更改目录按钮");
    check(!html.includes("dlg-start"), "index.html 已移除死控件「开始方式」");
    check(!appjs.includes("dlg-start"), "app.js 已移除死控件「开始方式」");
    check(!html.includes("view-login"), "index.html 无独立登录页");
    check(!appjs.includes("view-login"), "app.js 无独立登录页逻辑");
    check(html.includes("srv-base"), "设置页含服务器连接表单");

    // --- 自动重试渲染 (v0.17.0) ---
    check(appjs.includes("后自动重试"), "任务卡错误行显示自动重试倒计时");
    check(appjs.includes("d.retry_in"), "任务卡消费 TaskView.retry_in 字段");

    // --- 批量导入勾选列表 (v0.21.0, IDM 剪贴板批量下载) ---
    check(html.includes("batch-list") && html.includes("batch-picked"), "批量页有勾选列表与已选计数");
    check(appjs.includes("extractURLs") && appjs.includes("batchParse"), "批量页从文本提取链接并解析");
    check(appjs.includes("ProbeURL") && appjs.includes("startBatchProbe"), "批量列表异步探测大小 (ProbeURL 并发)");
    check(appjs.includes("batch-filters") && appjs.includes("batch-all"), "批量页有类型过滤与全选/全不选");

    // --- 批量导入改独立整页 (v0.26.2, IDM 同款可缩放列表) ---
    check(html.includes('id="view-batch"'), "批量导入是独立整页 (view-batch)");
    check(!html.includes("batch-dlg"), "旧弹窗壳 batch-dlg 已移除");
    check(html.includes('id="batch-back"'), "整页有返回按钮");
    check(appjs.includes('showView("batch")'), "openBatch 走整页视图");
    check(appjs.includes('$("#batch-back")'), "返回按钮接线 (showView dl)");
    check(!html.includes("max-height:220px"), "列表不再固定 220px (随窗口缩放)");
    check(css.includes("#view-batch") && css.includes("flex-direction: column"), "整页 flex 布局 (列表撑满剩余高度)");
    check(appjs.includes('class="brow'), "列表行是 div.brow (支持框选)");
    check(appjs.includes("dataset.bkey"), "框选行键覆盖批量列表 (data-bkey)");
    check(appjs.includes('attachRubberBand($("#batch-list")'), "批量列表挂了橡皮筋框选");

    // --- 批量页打磨 (v0.26.3): 列头排序/搜索/反选/移除所选/聚合/键盘 ---
    check(html.includes('id="batch-cols"') && html.includes("data-bsort"), "批量列表有列头 (文件名/大小/类型可点排序)");
    check(appjs.includes("renderBatchSortInd") && appjs.includes("batchCmp"), "列头三态排序 + 未知大小恒排尾");
    check(html.includes('id="batch-search"') && appjs.includes("batchQuery"), "批量列表有文件名搜索");
    check(html.includes('id="batch-invert"') && appjs.includes('$("#batch-invert")'), "有「反选」按钮");
    check(html.includes('id="batch-remove"') && appjs.includes('$("#batch-remove")'), "有「移除所选」按钮 (从列表剔除条目)");
    check(html.includes('id="batch-probe"') && appjs.includes("batch-probe"), "有探测进度指示 (完成自动隐藏)");
    check(appjs.includes("共 ${fmtSize(psum)}"), "已选计数带勾选项聚合大小");
    check(appjs.includes("batchAnchor"), "Shift+点击范围选择 (锚点)");
    check(appjs.includes('clearTimeout(batchAutoTimer); batchAutoTimer = null; showView("dl")'), "Esc 在批量页 = 返回下载页 (v0.35.5: 自动解析定时器同步清理)");
    check(appjs.includes("pollFailN"), "轮询失败可见化 (pollFailN, v0.35.5)");
    check(appjs.includes("TaskStates 超时"), "pollTasks 有挂起保护 (v0.35.5)");
    check(!/lets+pollTimers*=/.test(appjs), "pollTimer 死变量已清理 (v0.35.5)");
    check(appjs.includes("自动识别: HLS 流媒体"), "m3u8 链接徽标识别 (v0.35.5)");
  check(appjs.includes('EventsOn?.("session:expired"'), "session:expired 事件已接前端 (v0.35.5)");
  check(appjs.includes("onSessionExpired"), "会话过期处理收敛为单函数 (v0.35.5)");
  check(appjs.includes("data.ok === false"), "关机失败如实提示 (v0.35.5)");
  check(appjs.includes("keyed 差分渲染") && appjs.includes("node.__tpl"), "下载列表 keyed 差分渲染 (v0.36.0)");
  check(html.includes('id="dl-sort"'), "下载列表排序下拉 (v0.36.0)");
  check(html.includes("fc-down") && html.includes("fcount"), "筛选 chips 计数徽章 (v0.36.0)");
  check(html.includes('id="dl-retry-failed"') && html.includes('id="dl-clear-done"'), "重试失败/清除已完成一键按钮 (v0.36.0)");
  check(appjs.includes("afd-win-geom"), "窗口尺寸/位置记忆 (v0.36.0)");
  check(appjs.includes('e.key === "Delete"') && appjs.includes('e.key === " "'), "键盘 Del/Space 操作选中 (v0.36.0)");
  check(appjs.includes("function claimActiveTask"), "认领定位收敛为单函数 (v0.36.0)");
  check(appjs.includes("function handleCliRequest") && appjs.includes('EventsOn?.("cli:add"'), "命令行请求处理 + cli:add 事件 (v0.36.3)");
  check(appjs.includes('EventsEmit?.("frontend:ready")'), "前端就绪信号 (CLI 启动请求下发, v0.36.3)");
  check(appjs.includes("App.StartURLAsAdvanced(u, usable.length === 1 ? (req.name || \"\") : \"\", req.dir || \"\", 8"), "CLI 静默添加直建任务 (v0.36.3)");
  check(appjs.includes("function srvAvatarHTML") && appjs.includes("function srvAvaFallback"), "服务器头像 helper (img+fallback 切换, v0.36.1)");
  check(appjs.includes("function srvChipHTML") && appjs.includes("srv-chips"), "文件库服务器行身份 chip (v0.36.1)");
  check(appjs.includes("refreshSrvProfiles"), "服务器身份缓存层 (v0.36.1)");
  check(appjs.includes('srvAvatarHTML(s.url, s.user || "", "srv-ava-sm")'), "设置页服务器行头像化 (v0.36.1)");
  check(appjs.includes("ServerCardsRefresh"), "引擎强制刷新绑定已接前端 (v0.36.1)");
    check(appjs.includes("Ctrl+Enter 立即解析"), "粘贴区支持 Ctrl+Enter 立即解析");

    // --- 确认框 adv 空指针修复 (v0.26.5, v0.20.0 起单链接确认下载必炸) ---
    check(/const adv = confirmCtx\.adv[\s\S]{0,40}confirmCtx = null/.test(appjs) ||
          (appjs.indexOf("const adv = confirmCtx.adv") < appjs.indexOf("confirmCtx = null\n") && appjs.includes("const adv = confirmCtx.adv")),
      "cf-ok 先快照 adv 再置空 confirmCtx (置空后读取 = null.adv 必炸)");
    check(!/confirmCtx = null;[\s\S]{0,400}confirmCtx\.adv/.test(appjs), "置空 confirmCtx 后不得再读其字段");

    // --- 同链接去重 + "不再询问"落地 (v0.27.0) ---
    check(appjs.includes("ActiveTaskForURL"), "app.js 接线活动任务查询 (三处入口去重)");
    check(appjs.includes("该链接正在下载中 · 已为你定位任务"), "新建对话框: 已在下载 → 认领跳转而非拒绝");
    check(appjs.includes("点「开始下载」将直接定位该任务, 不会重复创建"), "确认框: 已在下载 → 认领语义 (点开始=定位, 不重复创建)");
    // v0.30.2: 认领路径收掉新建对话框 (不留在屏上挡应用)
    {
      const i1 = appjs.indexOf('if (!usable.length) {');
      const i2 = appjs.indexOf('$("#new-dlg").hidden = true;', i1);
      const i3 = appjs.indexOf('showView("dl");', i2);
      check(i1 >= 0 && i2 > i1 && i3 > i2, "新建对话框认领路径先收对话框再切视图");
    }
    // --- 剪贴板对齐 IDM: 复制弹添加框, 点开始才下载 (v0.29.0) ---
    // v0.38.0: 磁力链接已支持 — 与普通链接同路 (不再剔除/单独提示)
    check(appjs.includes('EventsOn?.("clipboard:urls"') && appjs.includes("openConfirm(urls)"), "剪贴板单链接 → 自动弹添加框 (磁力与普通链接同路)");
    check(!appjs.includes("clipboard:auto-added"), "静默自动添加事件已废除");
    check(!appjs.includes("SetClipboardAuto"), "SetClipboardAuto 调用已废除");
    check(appjs.includes('添加下载任务'), "确认框标题改为「添加下载任务」(IDM Add URL 同名)");
    check(!html.includes("batch-auto"), "批量页「以后直接添加」勾选框已移除");
    check(appjs.includes("条正在下载中已跳过"), "批量提交: 活动链接跳过计数提示");
    check(css.includes(".brow.sel"), "批量行选中态样式");

    // --- 自动建任务后关对话框 + 粘贴时当场提示 (v0.27.1) ---
    check(appjs.includes("关闭本窗口即可, 无需重复添加"), "对话框粘贴链接当场提示'已在下载中' (不用点下载才发现)");
    check(appjs.includes("dlgActiveQuery"), "对话框活动查询有去重缓存 (不每键一查)");

    // --- IDM 取消语义 + 点下载认领任务 (v0.28.0; v0.28.2 改用户勾选决定) ---
    check(html.includes('id="del-file-row"') && html.includes('id="del-file-chk"'), "删除确认框有「同时删除文件」勾选");
    check(appjs.includes("withFileChk"), "askDeleteConfirm 支持删除文件勾选 (第 4 参)");
    check(appjs.includes("defaultFileChk"), "勾选框默认值按任务构成决定 (v0.35.1: 全已完成→不勾)");
    check(appjs.includes("已完成的下载只删列表记录, 成品文件保留"), "全为已完成任务时提示成品保留");
    check(appjs.includes('$("#del-file-chk") ? $("#del-file-chk").checked : false'), "确认时把勾选状态传给回调");
    check(appjs.includes("已删除任务及文件"), "勾选删除文件的 toast");
    check(appjs.includes("已移除任务记录 (文件保留)"), "不勾选的 toast (文件保留)");
    check(appjs.includes("已为你定位任务"), "点下载遇到进行中任务 → 跳转定位 (不再只是拒绝)");
    // --- v0.35.4 协议矩阵 ---
    check(appjs.includes("自动识别: FTP 单源 + 断点续传"), "FTP 已对外开放 (引擎自 v0.24.0 就有完整客户端)");
    check(appjs.includes("暂不支持: SFTP (规划中)"), "SFTP 仍是规划中 (诚实标注)");
    // --- v0.38.0 BT/磁力已支持 (旧"规划中"文案全部退役) ---
    check(appjs.includes("自动识别: BT/磁力"), "新建对话框磁力徽标改为已支持文案");
    check(!appjs.includes("BT/磁力引擎规划中"), "磁力'规划中'文案全部退役");
    check(!appjs.includes("暂不支持: BT / 磁力"), "磁力'暂不支持'徽标退役");
    check(appjs.includes("App.StartMagnet("), "前端接线 StartMagnet 绑定 (新建/确认/批量/CLI 多入口)");
    check(appjs.includes("magnetNameOf"), "磁力展示名解析 (dn 参数, 回退 bt-<hash8>)");
    check(appjs.includes("urn:(?:btih|btmh)"), "extractURLs 支持磁力 (v1 btih / v2 btmh)");
    check(html.includes("BT / 磁力") && html.includes("已支持"), "设置页协议清单 BT/磁力 行改为已支持");
    check(wailsjs.includes("StartMagnet"), "wailsjs App.js/App.d.ts 手工补 StartMagnet shim (wails 2.17.1 不重生成)");
    check(html.includes("HLS / m3u8") && html.includes("已支持"), "设置页协议清单含 HLS (引擎早已支持)");
    check(html.includes(">FTP<") || html.includes(">FTP /"), "设置页协议清单含 FTP 行");
    // --- v0.35.3: 详情页取数不得自递归 (旧版 loadDetailExtra 调自己 → 无限 IPC) ---
    const lde = appjs.slice(appjs.indexOf('async function loadDetailExtra'), appjs.indexOf('async function loadDetailExtra') + 700);
    check(!lde.includes("{ loadDetailExtra(curTaskId)"), "loadDetailExtra 不自递归 (旧版打开详情页无限发 IPC)");
    check(appjs.includes('if (curView === "batch") renderBatchDlStat()'), "轮询时刷新批量页迷你状态条");
    // --- v0.35.3 流程项 ---
    check(html.includes('id="cf-never"') && appjs.includes("cf-never"), "剪贴板弹框有「以后不弹」出口 (关闭自动弹窗)");
    check(appjs.includes("正在获取文件大小"), "确认框探测文案面向用户 (不说内部实现)");
    check(html.includes('id="batch-dlstat"') && appjs.includes("renderBatchDlStat"), "批量页有下载状态迷你条 (整页设计保留, 不丢进度)");
    check(html.includes('id="batch-off-clip"'), "批量页有「关闭剪贴板监视」的指引链接");

    // --- 本地文件删除一律确认 (v0.35.1: 行内垃圾桶/批量 曾是单击即删) ---
    check(appjs.includes("此操作不可恢复 — 文件直接从磁盘删除, 不进回收站"),
      "本地文件删除有不可恢复警示 (行内/批量/右键 三路统一)");
    const delSeg = appjs.slice(appjs.indexOf('closest("[data-lib-delfile]")'), appjs.indexOf('closest("[data-lib-delsrv]")'));
    check(delSeg.includes("deleteLocalFiles(") && appjs.includes("deleteLocalFiles(keys) {") && appjs.includes("askDeleteConfirm"),
      "行内垃圾桶删除走确认框 (v0.36.0 收敛到统一入口 deleteLocalFiles)");
    check(appjs.includes('$(\"#loc-delbatch\").addEventListener("click", () => {'),
      "本地批量删除不再 async 即点即删 (走确认框)");

    // --- 详情页状态胶囊不再带速度 (v0.28.1: 大进度条里已有, 头部重复) ---
    check(appjs.includes('$("#dt-status").textContent = d.status === "down" ? "下载中"'),
      "详情页头部状态胶囊只报状态不带速度");
    check(!appjs.includes('下载中 · ${d.speed.toFixed(1)} MB/s'), "头部胶囊的重复速度已移除");
    // --- 大进度条: 速度居中, 百分比靠右 (v0.29.2) ---
    check(appjs.includes('class="pbar-text pbar-pct"'), "进度条百分比是独立的右端元素");
    check(css.includes(".pbar-text.pbar-pct { justify-content: flex-end"), "百分比右对齐样式");
    check(css.includes("#batch-cols") && css.includes(".bsz"), "列头与大小列有对齐样式 (tabular-nums 右对齐)");

    // --- 调度面板一级入口 (v0.22.0, IDM Scheduler 同级) ---
    check(html.includes("btn-sched") && html.includes("sched-cnt"), "工具栏有调度按钮与徽章 (一级入口)");
    check(html.includes("sched-dlg") && html.includes("sched-tasks"), "调度面板含定时任务列表");
    check(appjs.includes("CancelTaskSchedule") && appjs.includes("updateSchedBadge"), "取消定时 + 徽章接线");
    check(html.includes("sched-speed") && appjs.includes("SetSpeedSchedule"), "调度面板内可编辑计划限速");

    // --- 队列级周期调度 (v0.37.0, IDM Scheduler 队列语义: 启停时刻接管整队列) ---
    check(html.includes('id="qs-rules"') && html.includes('id="qs-hint"') && html.includes('id="qs-count"'), "调度面板有队列调度规则区 (qs-rules/qs-hint/qs-count)");
    check(html.includes("窗口内自动继续") && html.includes("窗口外自动暂停") && html.includes("跨午夜"), "队列调度文案 (含跨午夜语义说明)");
    check(appjs.includes("App.QueueSchedules") && appjs.includes("App.SetQueueSchedule") && appjs.includes("App.RemoveQueueSchedule"), "app.js 接线队列调度三绑定 (读/存/清除)");
    check(appjs.includes('type="time"') && appjs.includes("data-qssave") && appjs.includes("data-qsenabled"), "每队列一行: 启用勾选 + time 起止 + 保存按钮");
    check(wailsjs.includes("QueueSchedules") && wailsjs.includes("SetQueueSchedule") && wailsjs.includes("RemoveQueueSchedule") && wailsjs.includes("engine.QueueSchedule"), "wailsjs shim 已手工补 (App.js/App.d.ts/models.ts)");

    // --- keyed 差分渲染 (v0.36.0 引入的回归, v0.37.0 实机复现): 下载中的任务每轮
    //     600ms 轮询模板都变 → 旧卡没摘就追加新卡, 一个任务刷出 200+ 张历史快照卡
    //     (筛选计数却仍是「全部 1」)。renderList 必须以任务 id 为准: 一张卡、最新内容。 ---
    {
      const list = el("dl-list");
      list.children.length = 0;
      const row = (id, done, speed) => ({
        id, proto: "HTTP 直链", name: "a.mp4", size: 2550 * 1024 * 1024,
        done, speed, conns: 8, status: "down",
        source: "http://127.0.0.1:8899/a.mp4",
        per_node: [{ label: "127.0.0.1", bytes: done, segs: 8 }],
        chunks: [],
      });
      const keys = () => list.children.map((c) => c.dataset.open).join(",");
      const t = row("k1", 0, 0);
      global.__setTasks([t]);
      global.__renderList();
      check(list.children.length === 1 && keys() === "k1", "keyed 差分: 首次渲染 1 张卡 (key = 任务 id)");
      const first = list.children[0];
      // 同一任务连刷 5 轮进度 (每轮模板都变)
      for (let i = 1; i <= 5; i++) { t.done = i * 1024 * 1024; t.speed = 12 + i; global.__renderList(); }
      check(list.children.length === 1, "keyed 差分: 进度连刷 5 轮后列表仍只有 1 张卡 (旧卡必须摘掉)");
      check(list.children[0] !== first && keys() === "k1" && list.children[0].innerHTML.includes("17.0 MB/s"),
        "keyed 差分: 留下的是最新一轮内容的卡");
      const kept = list.children[0];
      global.__renderList();
      check(list.children[0] === kept && list.children.length === 1, "keyed 差分: 内容未变时复用原节点 (不重建)");
      // 两任务只有 B 的进度变 → A 节点原样复用, B 换新, 顺序不变
      const a = row("k2", 5 * 1024 * 1024, 3), b = row("k3", 6 * 1024 * 1024, 4);
      global.__setTasks([a, b]);
      global.__renderList();
      const na = list.children[0], nb = list.children[1];
      b.done = 7 * 1024 * 1024;
      global.__renderList();
      check(list.children.length === 2 && keys() === "k2,k3" && list.children[0] === na && list.children[1] !== nb,
        "keyed 差分: 仅 B 变 → A 节点复用, B 换新, 顺序不变");
      global.__setTasks([b, a]);
      global.__renderList();
      check(list.children.length === 2 && keys() === "k3,k2", "keyed 差分: 顺序变化按 appendChild 重排");
      global.__setTasks([b]);
      global.__renderList();
      check(list.children.length === 1 && keys() === "k3", "keyed 差分: 任务移除后旧卡清掉");
    }

    // --- 剩余时间下限 (v0.37.0 实机: 起步瞬间 speed 是 2e-10 这种"大于 0"的极小值 → 列表卡
    //     显示「0.0 MB/s · 剩余 218181879682 分 51 秒」): 速度显示成 0.0 MB/s 时不给剩余
    //     时间; 列表卡与详情概览共用 etaSecOf, 口径一致。 ---
    {
      const etaRow = (speed) => global.__taskRow(Object.assign({}, guestTask, {
        size: 2550 * 1024 * 1024, done: 5 * 1024 * 1024, speed,
      }));
      check(etaRow(2e-10).includes("0.0 MB/s") && !etaRow(2e-10).includes("剩余"),
        "剩余时间: 速度显示为 0.0 MB/s 时卡片不给剩余时间 (旧版「剩余 218181879682 分」)");
      check(etaRow(17).includes("剩余 2 分 30 秒"), "剩余时间: 正常速度照常显示 (2545 MB / 17 MB/s)");
      check(!etaRow(0.049).includes("剩余") && etaRow(0.05).includes("剩余"),
        "剩余时间: 下限 0.05 MB/s (toFixed(1) 恰好显示 0.1 的临界值)");
      check(!global.__taskRow(Object.assign({}, guestTask, { status: "done", speed: 17 })).includes("剩余"),
        "剩余时间: 非下载中状态不算");
      const slow = Object.assign({}, guestTask, { size: 2550 * 1024 * 1024, done: 5 * 1024 * 1024, speed: 2e-10 });
      global.__setTasks([slow]);
      global.__openDetail(slow.id);
      global.__setTab("ov");
      global.__renderDetail();
      const ovSlow = el("dt-ov")._html;
      check(ovSlow.includes("剩余 <b>--</b>") && !/剩余 <b>\d/.test(ovSlow), "剩余时间: 详情概览同口径 (极小速度显示 --)");
      global.__setTasks([Object.assign({}, slow, { speed: 17 })]);
      global.__renderDetail();
      check(el("dt-ov")._html.includes("剩余 <b>2 分 30 秒</b>"), "剩余时间: 详情概览正常速度照常显示");
    }

    // --- fmtEta 进位 (实机: 剩余 59.6s 显示「0 分 60 秒」, 119.5s 显示「1 分 60 秒」):
    //     先取整再拆分位, 秒满 60 进位成分钟; 剩余/已用/历史用时同源共用。 ---
    check(global.__fmtEta(59.4) === "0 分 59 秒", "fmtEta: 59.4s → 0 分 59 秒 (行为不变)");
    check(global.__fmtEta(59.6) === "1 分 0 秒", "fmtEta: 59.6s → 1 分 0 秒 (旧版「0 分 60 秒」)");
    check(global.__fmtEta(119.5) === "2 分 0 秒", "fmtEta: 119.5s → 2 分 0 秒 (旧版「1 分 60 秒」)");
    check(global.__fmtEta(149.7) === "2 分 30 秒", "fmtEta: 149.7s → 2 分 30 秒 (行为不变)");
    check(global.__fmtEta(0) === "0 分 0 秒" && global.__fmtEta(-5) === "--" && global.__fmtEta(Infinity) === "--",
      "fmtEta: 0/负数/无穷大边界");

    console.log(fail === 0 ? "\n全部通过 ✓" : `\n${fail} 项失败`);
    process.exit(fail === 0 ? 0 : 1);
  });
}, 400);
