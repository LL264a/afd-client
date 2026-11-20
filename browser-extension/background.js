/**
 * background.js —— MV3 service worker。
 * 职责：注册右键菜单；点击菜单时把链接送入 send 桥接页，或打开 popup 抓取页面链接。
 * 不申请 downloads/webRequest —— 不做浏览器下载接管，只把"下载意图"递给 AFD 客户端。
 */

'use strict';

importScripts('shared.js');

var MENU_LINK = 'afd-link';    // 链接右键
var MENU_MEDIA = 'afd-media';  // 视频/音频右键
var MENU_PAGE = 'afd-page';    // 页面右键（抓取全部链接）

/** （重建）右键菜单。removeAll 后再建，保证幂等，避免重复 id 报错。 */
function buildMenus() {
  chrome.contextMenus.removeAll(function () {
    chrome.contextMenus.create({
      id: MENU_LINK,
      title: '用 AFD 下载此链接',
      contexts: ['link']
    });
    chrome.contextMenus.create({
      id: MENU_MEDIA,
      title: '用 AFD 下载此媒体',
      contexts: ['video', 'audio']
    });
    chrome.contextMenus.create({
      id: MENU_PAGE,
      title: 'AFD: 抓取本页全部链接',
      contexts: ['page']
    });
  });
}

chrome.runtime.onInstalled.addListener(function () { buildMenus(); });
chrome.runtime.onStartup.addListener(function () { buildMenus(); });

/**
 * 打开抓取 popup：
 * 1. 把目标 tabId 写入 storage.session（popup 优先消费）；
 * 2. 优先 chrome.action.openPopup()（Chrome 127+，右键菜单点击算用户手势）；
 * 3. 失败或不支持时，退回"标签页模式"——把 popup.html 当普通页打开，功能一致。
 */
async function openGrabPopup(tabId) {
  await chrome.storage.session.set({ afdPendingGrab: { tabId: tabId, ts: Date.now() } });

  var popupUrl = chrome.runtime.getURL('popup.html');
  if (typeof chrome.action.openPopup === 'function') {
    try {
      await chrome.action.openPopup();
      return;
    } catch (e) {
      // 某些版本/环境下 openPopup 需要额外条件，退回标签页模式
      console.warn('[AFD] openPopup 失败，退回标签页模式:', e && e.message);
    }
  }
  await chrome.tabs.create({ url: popupUrl + '?mode=tab&tabId=' + tabId });
}

chrome.contextMenus.onClicked.addListener(function (info, tab) {
  if (info.menuItemId === MENU_LINK || info.menuItemId === MENU_MEDIA) {
    var url = info.srcUrl || info.linkUrl;
    if (!url || !isDownloadableUrl(url)) return;
    // 建议目录由 send 桥接页统一从设置读取，这里只递链接
    queueSend([{ url: url, name: guessFilenameFromUrl(url) }]).catch(function (e) {
      console.error('[AFD] 打开发送桥接页失败:', e);
    });
    return;
  }

  if (info.menuItemId === MENU_PAGE) {
    var tabId = (typeof info.tabId === 'number' && info.tabId >= 0) ? info.tabId
      : (tab && tab.id >= 0 ? tab.id : -1);
    if (tabId < 0) return;
    openGrabPopup(tabId).catch(function (e) {
      console.error('[AFD] 打开抓取页面失败:', e);
    });
  }
});
