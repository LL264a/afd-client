/**
 * send.js —— 发送桥接页。
 * 从 storage.session 取出待发送列表，逐条触发 afd://download 协议；
 * 客户端每条都会弹确认框（防 drive-by），本页只负责"递链接"。
 * 发送完毕后按设置倒计时自动关闭。
 */

'use strict';

(function () {
  var els = {};
  ['statusBar', 'itemList', 'footInfo', 'progressWrap', 'progressBar',
   'btnResend', 'btnClose', 'countdown'].forEach(function (id) { els[id] = document.getElementById(id); });

  var items = [];          // [{url, name}]
  var dir = '';            // 建议保存目录（来自设置）
  var sendDelayMs = 800;   // 两条之间的间隔
  var autoCloseSec = 15;   // 自动关闭倒计时（0 = 不关闭）
  var sending = false;
  var closeTimer = null;
  var closeLeft = 0;

  function setStatus(text, cls) {
    els.statusBar.textContent = text;
    els.statusBar.className = 'status' + (cls ? ' ' + cls : '');
  }

  /** 触发一次自定义协议：隐藏锚点点击（协议已注册时页面不会被导航走）。 */
  function launchProtocol(afdUrl) {
    var a = document.createElement('a');
    a.href = afdUrl;
    a.rel = 'noopener';
    a.style.display = 'none';
    document.body.appendChild(a);
    a.click();
    a.remove();
  }

  function makeRow(item) {
    var row = document.createElement('label');
    row.className = 'item';
    var main = document.createElement('div');
    main.className = 'item-main';
    var name = document.createElement('div');
    name.className = 'item-name';
    name.textContent = item.name || item.url;
    var url = document.createElement('div');
    url.className = 'item-url';
    url.textContent = item.url;
    main.appendChild(name);
    main.appendChild(url);
    var st = document.createElement('span');
    st.className = 'badge st';
    st.textContent = '待发送';
    row.appendChild(main);
    row.appendChild(st);
    row.setAttribute('data-status', 'pending');
    return row;
  }

  function renderList() {
    els.itemList.textContent = '';
    items.forEach(function (it) { els.itemList.appendChild(makeRow(it)); });
    els.footInfo.textContent = '共 ' + items.length + ' 条 · 目标目录: ' + (dir || '（未设置，由 AFD 决定）');
    updateProgress(0);
  }

  function updateProgress(done) {
    if (!items.length) return;
    els.progressWrap.classList.remove('hidden');
    var pct = Math.round((done / items.length) * 100);
    els.progressBar.style.width = pct + '%';
    els.footInfo.textContent = '已触发 ' + done + ' / ' + items.length +
      ' 条 · 目标目录: ' + (dir || '（未设置，由 AFD 决定）');
  }

  function sleep(ms) { return new Promise(function (r) { setTimeout(r, ms); }); }

  async function sendAll() {
    if (sending || !items.length) return;
    sending = true;
    els.btnResend.disabled = true;
    cancelAutoClose();

    var rows = els.itemList.querySelectorAll('.item');
    for (var i = 0; i < items.length; i++) {
      var it = items[i];
      var st = rows[i] ? rows[i].querySelector('.st') : null;
      try {
        if (!isDownloadableUrl(it.url)) throw new Error('不支持的协议');
        launchProtocol(buildAfdUrl(it.url, it.name || '', dir));
        if (st) { st.textContent = '已触发'; st.classList.add('sent'); rows[i].setAttribute('data-status', 'sent'); }
      } catch (e) {
        if (st) { st.textContent = '失败'; st.classList.add('failed'); rows[i].setAttribute('data-status', 'failed'); }
      }
      updateProgress(i + 1);
      if (i < items.length - 1) await sleep(Math.max(150, sendDelayMs));
    }

    sending = false;
    els.btnResend.disabled = false;
    setStatus('全部已触发 —— 请在 AFD 客户端的确认对话框中逐条确认。', 'ok');
    startAutoClose();
  }

  function cancelAutoClose() {
    if (closeTimer) { clearInterval(closeTimer); closeTimer = null; }
    els.countdown.textContent = '';
  }

  function startAutoClose() {
    cancelAutoClose();
    if (!autoCloseSec || autoCloseSec <= 0) return;
    closeLeft = autoCloseSec;
    els.countdown.textContent = closeLeft + 's 后自动关闭';
    closeTimer = setInterval(function () {
      closeLeft -= 1;
      if (closeLeft <= 0) {
        cancelAutoClose();
        window.close();
        return;
      }
      els.countdown.textContent = closeLeft + 's 后自动关闭（发送/关闭按钮可取消）';
    }, 1000);
  }

  async function init() {
    var settings = { defaultDir: '', sendDelayMs: 800, autoCloseSec: 15 };
    try { settings = await loadSettings(); } catch (e) { /* 用默认 */ }
    dir = settings.defaultDir || '';
    sendDelayMs = Number(settings.sendDelayMs) > 0 ? Number(settings.sendDelayMs) : 800;
    autoCloseSec = Number(settings.autoCloseSec) >= 0 ? Number(settings.autoCloseSec) : 15;

    els.btnResend.addEventListener('click', function () { cancelAutoClose(); sendAll(); });
    els.btnClose.addEventListener('click', function () { window.close(); });

    try {
      var got = await chrome.storage.session.get('afdPendingSend');
      var payload = got && got.afdPendingSend;
      if (!payload || !Array.isArray(payload.items) || !payload.items.length) {
        throw new Error('没有待发送的链接（请从 popup 或右键菜单发起）');
      }
      if (Date.now() - payload.ts > 60000) {
        throw new Error('待发送列表已过期，请重新发起');
      }
      await chrome.storage.session.remove('afdPendingSend');
      items = payload.items.filter(function (it) { return it && it.url; });
    } catch (e) {
      items = [];
      renderList();
      setStatus(e && e.message ? e.message : String(e), 'error');
      return;
    }

    renderList();
    setStatus('准备发送 ' + items.length + ' 条链接…');
    sendAll();
  }

  init();
})();
