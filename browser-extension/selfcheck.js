/**
 * selfcheck.js —— 扩展静态自检（无浏览器环境下的验证）。
 * 校验内容：
 *   1. manifest.json 可解析且满足 MV3 必需字段；
 *   2. 权限集合不超出设计白名单（contextMenus/storage/activeTab/scripting）；
 *   3. manifest 引用的所有资源文件存在，图标 PNG 魔数与尺寸正确；
 *   4. 所有 .js 通过 node --check 语法检查；
 *   5. HTML 里引用的本地资源存在；
 *   6. background.js 右键菜单 id 无重复、必需菜单齐全。
 * 运行: node selfcheck.js （可在任意 cwd 下运行，路径基于本文件所在目录）
 * 全部通过退出码 0，否则 1。
 */

'use strict';

const fs = require('fs');
const path = require('path');
const { spawnSync } = require('child_process');

const ROOT = __dirname;
let failed = 0;
let passed = 0;

function ok(msg) { passed++; console.log('  [PASS] ' + msg); }
function fail(msg) { failed++; console.log('  [FAIL] ' + msg); }
function section(title) { console.log('\n== ' + title + ' =='); }

function readText(p) { return fs.readFileSync(p, 'utf8'); }
function exists(p) { return fs.existsSync(p) && fs.statSync(p).isFile(); }

/* ---------- 1. manifest ---------- */

let manifest = null;
section('manifest.json 结构 (MV3)');
try {
  manifest = JSON.parse(readText(path.join(ROOT, 'manifest.json')));
  ok('manifest.json 可解析');
} catch (e) {
  fail('manifest.json 解析失败: ' + e.message);
  finish();
}

if (manifest) {
  if (manifest.manifest_version === 3) ok('manifest_version = 3');
  else fail('manifest_version 必须为 3, 当前: ' + manifest.manifest_version);

  if (manifest.name && typeof manifest.name === 'string') ok('name: ' + manifest.name);
  else fail('缺少 name');

  if (manifest.version && /^\d+(\.\d+){0,3}$/.test(manifest.version)) ok('version: ' + manifest.version);
  else fail('version 缺失或格式非法: ' + manifest.version);

  if (manifest.background && manifest.background.service_worker) {
    const sw = path.join(ROOT, manifest.background.service_worker);
    if (exists(sw)) ok('background.service_worker 存在: ' + manifest.background.service_worker);
    else fail('background.service_worker 文件不存在: ' + manifest.background.service_worker);
  } else {
    fail('缺少 background.service_worker');
  }

  const ALLOWED_PERMS = ['contextMenus', 'storage', 'activeTab', 'scripting'];
  const perms = manifest.permissions || [];
  const extra = perms.filter(function (p) { return ALLOWED_PERMS.indexOf(p) < 0; });
  if (extra.length === 0) ok('permissions 最小集: [' + perms.join(', ') + ']');
  else fail('permissions 超出白名单: ' + extra.join(', '));
  const missing = ALLOWED_PERMS.filter(function (p) { return perms.indexOf(p) < 0; });
  if (missing.length === 0) ok('设计权限全部声明');
  else fail('缺少设计权限: ' + missing.join(', '));

  if (manifest.action && manifest.action.default_popup) {
    if (exists(path.join(ROOT, manifest.action.default_popup))) {
      ok('action.default_popup 存在: ' + manifest.action.default_popup);
    } else fail('action.default_popup 文件不存在');
  } else fail('缺少 action.default_popup');

  if (manifest.options_ui && manifest.options_ui.page) {
    if (exists(path.join(ROOT, manifest.options_ui.page))) {
      ok('options_ui.page 存在: ' + manifest.options_ui.page);
    } else fail('options_ui.page 文件不存在');
  } else fail('缺少 options_ui.page');

  if (manifest.minimum_chrome_version) ok('minimum_chrome_version: ' + manifest.minimum_chrome_version);
  else fail('缺少 minimum_chrome_version');
}

/* ---------- 2. manifest 引用的图标 ---------- */

section('图标资源');
const iconRefs = {};
if (manifest && manifest.icons) Object.assign(iconRefs, manifest.icons);
if (manifest && manifest.action && manifest.action.default_icon) Object.assign(iconRefs, manifest.action.default_icon);

Object.keys(iconRefs).forEach(function (sizeKey) {
  const p = path.join(ROOT, iconRefs[sizeKey]);
  if (!exists(p)) {
    fail('图标不存在: ' + iconRefs[sizeKey]);
    return;
  }
  const buf = fs.readFileSync(p);
  const isPng = buf.length > 24 &&
    buf[0] === 0x89 && buf[1] === 0x50 && buf[2] === 0x4e && buf[3] === 0x47 &&
    buf[4] === 0x0d && buf[5] === 0x0a && buf[6] === 0x1a && buf[7] === 0x0a;
  if (!isPng) {
    fail('图标不是有效 PNG: ' + iconRefs[sizeKey]);
    return;
  }
  const w = buf.readUInt32BE(16);
  const h = buf.readUInt32BE(20);
  if (String(w) === String(sizeKey) && w === h) {
    ok(iconRefs[sizeKey] + ' (' + w + 'x' + h + ')');
  } else {
    fail(iconRefs[sizeKey] + ' 尺寸 ' + w + 'x' + h + ' 与声明键 ' + sizeKey + ' 不符');
  }
});

/* ---------- 3. JS 语法检查 ---------- */

section('JS 语法 (node --check)');
const jsFiles = fs.readdirSync(ROOT).filter(function (f) { return f.endsWith('.js'); });
jsFiles.push(path.join('icons', 'gen-icons.js'));
jsFiles.forEach(function (f) {
  const abs = path.join(ROOT, f);
  const r = spawnSync(process.execPath, ['--check', abs], { encoding: 'utf8' });
  if (r.status === 0) ok(f);
  else fail(f + ' 语法错误:\n' + (r.stderr || r.stdout).trim());
});

/* ---------- 4. HTML 引用资源 ---------- */

section('HTML 引用资源');
['popup.html', 'options.html', 'send.html'].forEach(function (html) {
  const abs = path.join(ROOT, html);
  if (!exists(abs)) { fail(html + ' 不存在'); return; }
  const src = readText(abs);
  const refRe = /(?:src|href)\s*=\s*"([^"]+)"/g;
  let m;
  let found = 0;
  while ((m = refRe.exec(src)) !== null) {
    const ref = m[1];
    if (/^(https?:|data:|chrome:|#)/.test(ref)) continue;
    const file = ref.split(/[?#]/)[0];
    if (!file) continue;
    found++;
    if (exists(path.join(ROOT, file))) ok(html + ' -> ' + file);
    else fail(html + ' 引用不存在: ' + file);
  }
  if (found === 0) fail(html + ' 未引用任何本地资源(异常)');
});

/* ---------- 5. 右键菜单 id ---------- */

section('右键菜单 id');
const bgPath = path.join(ROOT, 'background.js');
if (exists(bgPath)) {
  const bg = readText(bgPath);
  // 1) 解析顶部常量: var MENU_LINK = 'afd-link';
  const consts = {};
  const constRe = /var\s+(MENU_\w+)\s*=\s*(['"])([^'"]+)\2/g;
  let cm;
  while ((cm = constRe.exec(bg)) !== null) consts[cm[1]] = cm[3];
  // 2) 收集菜单 id（字符串字面量或 MENU_* 常量引用）
  const seen = {};
  let dup = false;
  const idRe = /\bid:\s*(['"])([^'"]+)\1/g;
  let m;
  while ((m = idRe.exec(bg)) !== null) {
    const id = m[2];
    if (seen[id]) { dup = true; fail('菜单 id 重复: ' + id); }
    seen[id] = true;
  }
  const varRe = /\bid:\s*(MENU_\w+)/g;
  while ((m = varRe.exec(bg)) !== null) {
    const id = consts[m[1]];
    if (!id) { fail('菜单 id 引用了未定义常量: ' + m[1]); continue; }
    if (seen[id]) { dup = true; fail('菜单 id 重复: ' + id); }
    seen[id] = true;
  }
  if (!dup) ok('菜单 id 无重复: ' + Object.keys(seen).sort().join(', '));
  ['afd-link', 'afd-page', 'afd-media'].forEach(function (need) {
    if (seen[need]) ok('必需菜单存在: ' + need);
    else fail('缺少必需菜单 id: ' + need);
  });
  if (/importScripts\(\s*['"]shared\.js['"]\s*\)/.test(bg)) ok('background.js 引入 shared.js');
  else fail('background.js 未引入 shared.js');
} else {
  fail('background.js 不存在');
}

/* ---------- 汇总 ---------- */

function finish() {
  console.log('\n========================================');
  console.log('通过 ' + passed + ' 项, 失败 ' + failed + ' 项');
  console.log(failed === 0 ? 'SELFCHECK OK' : 'SELFCHECK FAILED');
  process.exit(failed === 0 ? 0 : 1);
}
finish();
