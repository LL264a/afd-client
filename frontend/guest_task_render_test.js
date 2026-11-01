// frontend/guest_task_render_test.js — 游客模式任务详情「节点」页签渲染验证。
//
// 目的: 断言游客直链任务的详情里**没有**集群节点语义 (无「供流中」/「节点进度」
// / SZ / HK), 只显示下载来源主机; 集群任务才显示 SZ/HK 分段明细。
// 跑法: node frontend/guest_task_render_test.js

const fs = require("fs");
const path = require("path");
const html = fs.readFileSync(path.join(__dirname, "dist", "index.html"), "utf8");
const appjs = fs.readFileSync(path.join(__dirname, "dist", "app.js"), "utf8");

// ---- 最小 DOM stub: 记录 innerHTML, 记录 querySelector 命中 ----
const store = {};
function mkEl(tag) {
  const e = {
    tag, children: [], style: {}, dataset: {}, value: "",
    hidden: false, _html: "", _text: "",
    classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
    appendChild(c) { this.children.push(c); return c; },
    querySelector() { return mkEl("div"); },
    querySelectorAll() { return []; },
    addEventListener() {}, closest() { return null; },
    getAttribute() { return ""; }, setAttribute() {},
    click() {}, remove() {}, focus() {},
    get firstChild() { return null; }, lastChild: null, childNodes: [],
  };
  // innerHTML / textContent 联动 — esc() 依赖: 建元素 → 设 textContent → 取 innerHTML
  Object.defineProperty(e, "innerHTML", {
    get() { return e._html; },
    set(v) { e._html = String(v); },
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
const App = {
  Version: async () => "v0.4.0",
  DefaultDir: async () => "E:\\Download",
  Session: async () => ({ mode: "empty" }),
  Unauthorized: async () => false,
  RememberedURL: async () => "",
  Login: async () => ({ mode: "cluster" }),
  Logout: async () => {},
  ListFiles: async () => [],
  ClusterNodes: async () => [],
  StartTask: async () => "t1",
  StartURL: async () => "u1",
  TaskStates: async () => [],
  PauseTask() {}, ResumeTask() {}, RemoveTask() {},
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
    "(function(){ global.__T = null; global.__renderDetail = renderDetail; global.__openDetail = openDetail; global.__setTasks = (t) => { tasks = t; }; global.__setTab = (t) => { curTab = t; }; })();"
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

  // --- 游客任务 ---
  global.__setTasks([guestTask]);
  global.__openDetail("u1");
  global.__setTab("nodes");
  global.__renderDetail();
  const g = el("dt-nodes")._html;
  check(g.includes("下载来源"), "游客任务节点页签显示「下载来源」");
  check(!g.includes("供流中"), "游客任务不含「供流中」");
  check(!g.includes("节点进度"), "游客任务不含「节点进度」表头");
  check(!g.includes("SZ") && !g.includes("HK"), "游客任务不含 SZ/HK");
  check(g.includes("127.0.0.1"), "游客任务显示下载来源主机");

  // --- 集群任务 ---
  global.__setTasks([clusterTask]);
  global.__openDetail("t1");
  global.__setTab("nodes");
  global.__renderDetail();
  const c = el("dt-nodes")._html;
  check(c.includes("供流中"), "多源任务来源页签显示「供流中」");
  check(c.includes("来源进度"), "多源任务含来源进度列");
  check(c.includes("SZ") && c.includes("HK"), "集群任务显示 SZ/HK 各自分段");

  // --- 链接页签 ---
  global.__setTab("links");
  global.__renderDetail();
  const cl = el("dt-links")._html;
  check(!cl.includes("/api/files/download?name=") || cl.includes("服务器直链"), "链接页签渲染正常");

  // 游客首屏不应有登录表单 (v0.5.0: 登录在设置页)
  check(!html.includes("view-login"), "index.html 无独立登录页");
  check(!appjs.includes("view-login"), "app.js 无独立登录页逻辑");
  check(html.includes("srv-base"), "设置页含服务器连接表单");

  console.log(fail === 0 ? "\n全部通过 ✓" : `\n${fail} 项失败`);
  process.exit(fail === 0 ? 0 : 1);
}, 400);
