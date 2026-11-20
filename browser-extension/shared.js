/**
 * shared.js —— 扩展内公共逻辑。
 * 被 background.js (importScripts)、popup.js、send.js、options.js 引用。
 * 不依赖任何 chrome.* API 的函数保持纯净，方便在任意上下文使用。
 */

'use strict';

/** AFD 客户端注册的自定义协议（客户端侧永远弹用户确认框，防止网页 drive-by）。 */
var AFD_PROTOCOL = 'afd://download';

/** 默认设置（chrome.storage.sync 的兜底值）。 */
var DEFAULT_SETTINGS = {
  // 传给 AFD 客户端的建议保存目录（可留空，客户端确认框里仍可修改）
  defaultDir: '',
  // popup 过滤栏里的常用扩展名（逗号分隔，不含点）
  filterExts: 'zip,rar,7z,exe,msi,apk,mp4,mkv,webm,m3u8,mp3,flac,iso,pdf,epub',
  // 批量发送时两条链接之间的间隔（毫秒），给客户端确认框留出时间
  sendDelayMs: 800,
  // send 桥接页发送完毕后的自动关闭倒计时（秒，0 = 不自动关闭）
  autoCloseSec: 15
};

/**
 * 构造 afd://download 协议链接。
 * 协议格式: afd://download?url=<urlencoded>&name=<enc>&dir=<enc>
 * @param {string} url  原始资源链接（http/https/ftp）
 * @param {string} [name] 建议文件名
 * @param {string} [dir]  建议保存目录
 * @returns {string}
 */
function buildAfdUrl(url, name, dir) {
  var s = AFD_PROTOCOL + '?url=' + encodeURIComponent(url);
  if (name) s += '&name=' + encodeURIComponent(String(name));
  if (dir) s += '&dir=' + encodeURIComponent(String(dir));
  return s;
}

/**
 * 从 URL 里猜一个文件名：取 path 最后一段并尝试解码，失败则退回主机名。
 * @param {string} url
 * @returns {string}
 */
function guessFilenameFromUrl(url) {
  var name = '';
  try {
    var u = new URL(url);
    var seg = u.pathname.split('/').pop() || '';
    try { seg = decodeURIComponent(seg); } catch (e) { /* 保留原样 */ }
    if (seg && /^[\w.\-\u4e00-\u9fa5]+$/.test(seg)) name = seg;
    if (!name) name = u.hostname;
  } catch (e) {
    name = url;
  }
  return name;
}

/** 读取设置（合并默认值）。 */
function loadSettings() {
  return chrome.storage.sync.get(DEFAULT_SETTINGS);
}

/** 解析逗号分隔的扩展名列表为小写、带点、去空的数组。 */
function parseExtList(raw) {
  return String(raw || '')
    .split(/[,\s;]+/)
    .map(function (s) { s = s.trim().toLowerCase(); return s ? (s[0] === '.' ? s : '.' + s) : ''; })
    .filter(Boolean);
}

/** 是否为可交给 AFD 的协议（http/https/ftp）。 */
function isDownloadableUrl(url) {
  var u;
  try { u = new URL(url); } catch (e) { return false; }
  return u.protocol === 'http:' || u.protocol === 'https:' || u.protocol === 'ftp:';
}

/**
 * 把一批待下载链接写入 storage.session，并打开 send.html 桥接页。
 * 桥接页逐条触发 afd:// 协议，客户端每条都会弹确认框。
 * @param {Array<{url: string, name?: string}>} items
 */
async function queueSend(items) {
  var payload = { items: items, ts: Date.now() };
  await chrome.storage.session.set({ afdPendingSend: payload });
  await chrome.tabs.create({ url: chrome.runtime.getURL('send.html') });
}

/* 供 service worker（无 window）使用：兼容挂到全局。 */
if (typeof globalThis !== 'undefined') {
  globalThis.AFD_SHARED = {
    AFD_PROTOCOL: AFD_PROTOCOL,
    DEFAULT_SETTINGS: DEFAULT_SETTINGS,
    buildAfdUrl: buildAfdUrl,
    guessFilenameFromUrl: guessFilenameFromUrl,
    loadSettings: loadSettings,
    parseExtList: parseExtList,
    isDownloadableUrl: isDownloadableUrl,
    queueSend: queueSend
  };
}
