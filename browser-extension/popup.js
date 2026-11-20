/**
 * popup.js —— 抓取结果面板。
 * 展示当前页面收集到的链接：分组（疑似媒体 / 其他链接）、按扩展名过滤、勾选后批量送 AFD。
 * 打开方式：
 *   - 工具栏点击：扫描当前活动标签页；
 *   - 右键"抓取本页全部链接"：优先 popup（Chrome 127+ openPopup），否则标签页模式 ?mode=tab&tabId=N。
 */

'use strict';

(function () {
  var params = new URLSearchParams(location.search);
  var TAB_MODE = params.get('mode') === 'tab';

  var state = {
    items: [],            // 全量链接
    checked: new Set(),   // 勾选的 url
    filters: new Set(),   // 生效的过滤器: '__media' 或 '.ext'
    filterPref: [],       // 设置里的常用扩展名
    pageHost: ''
  };

  var els = {};
  ['headText', 'statusBar', 'hintBar', 'filterBar', 'toolbar', 'linkList',
   'checkAll', 'selInfo', 'btnSend', 'btnSendMedia', 'btnRefresh', 'btnOptions', 'footInfo', 'mediaChip']
    .forEach(function (id) { els[id] = document.getElementById(id); });

  function setStatus(text, cls) {
    els.statusBar.textContent = text;
    els.statusBar.className = 'status' + (cls ? ' ' + cls : '');
  }

  /* ---------- 目标标签页解析 ---------- */

  async function resolveTargetTab() {
    // 1) 标签页模式: URL 指定的 tabId
    var wantId = Number(params.get('tabId'));
    if (TAB_MODE && Number.isInteger(wantId) && wantId > 0) {
      try { return await chrome.tabs.get(wantId); } catch (e) { /* 继续兜底 */ }
    }
    // 2) 右键菜单 openPopup 路径: background 暂存的目标 tab
    try {
      var got = await chrome.storage.session.get('afdPendingGrab');
      var grab = got && got.afdPendingGrab;
      if (grab && Date.now() - grab.ts < 15000) {
        await chrome.storage.session.remove('afdPendingGrab');
        try { return await chrome.tabs.get(grab.tabId); } catch (e) { /* 继续兜底 */ }
      }
    } catch (e) { /* session 存储不可用时忽略 */ }
    // 3) 工具栏点击: 当前活动标签页
    var tabs = await chrome.tabs.query({ active: true, currentWindow: true });
    return tabs && tabs[0] ? tabs[0] : null;
  }

  /* ---------- 注入采集 ---------- */

  async function scanTab(tab) {
    if (!tab || typeof tab.id !== 'number' || tab.id < 0) throw new Error('restricted');
    // 快速预检（无 tabs 权限时 tab.url 可能为空，最终以注入结果为准）
    if (tab.url && !/^(https?|ftp):/i.test(tab.url)) throw new Error('restricted');

    await chrome.scripting.executeScript({
      target: { tabId: tab.id },
      files: ['content.js']
    });
    var inj = await chrome.scripting.executeScript({
      target: { tabId: tab.id },
      func: function () { return window.__afdCollectPageLinks(); }
    });
    var res = inj && inj[0] && inj[0].result;
    if (!res || !res.items) throw new Error('no-result');
    return res;
  }

  /* ---------- 过滤 chips ---------- */

  function buildChips() {
    // 清掉动态 chip（保留"全部"与"疑似媒体"）
    Array.prototype.slice.call(els.filterBar.querySelectorAll('.chip[data-dyn]'))
      .forEach(function (n) { n.remove(); });

    var counts = {};
    state.items.forEach(function (it) {
      var key = it.ext || '__none';
      counts[key] = (counts[key] || 0) + 1;
    });

    // 排序: 设置里的常用扩展名优先，其余按出现次数
    var keys = Object.keys(counts).filter(function (k) { return k !== '__none'; });
    keys.sort(function (a, b) {
      var ia = state.filterPref.indexOf(a), ib = state.filterPref.indexOf(b);
      if (ia >= 0 || ib >= 0) {
        if (ia < 0) ia = 999; if (ib < 0) ib = 999;
        return ia - ib;
      }
      return counts[b] - counts[a];
    });
    keys = keys.slice(0, 16);

    keys.forEach(function (ext) {
      var btn = document.createElement('button');
      btn.className = 'chip';
      btn.setAttribute('data-dyn', '1');
      btn.setAttribute('data-filter', ext);
      btn.textContent = ext;
      var n = document.createElement('span');
      n.className = 'n';
      n.textContent = String(counts[ext]);
      btn.appendChild(n);
      btn.addEventListener('click', onChipClick);
      els.filterBar.appendChild(btn);
    });

    // 疑似媒体 chip
    var mediaCount = state.items.filter(function (it) { return it.isMedia; }).length;
    if (mediaCount > 0) {
      els.mediaChip.classList.remove('hidden');
      els.mediaChip.innerHTML = '疑似媒体 <span class="n">' + mediaCount + '</span>';
    }
  }

  function onChipClick(ev) {
    var btn = ev.currentTarget;
    var f = btn.getAttribute('data-filter');
    if (f === '__all') {
      state.filters.clear();
    } else {
      if (state.filters.has(f)) state.filters.delete(f);
      else state.filters.add(f);
    }
    syncChipActive();
    render();
  }

  function syncChipActive() {
    Array.prototype.slice.call(els.filterBar.querySelectorAll('.chip')).forEach(function (btn) {
      var f = btn.getAttribute('data-filter');
      var active = (f === '__all') ? state.filters.size === 0 : state.filters.has(f);
      btn.classList.toggle('active', active);
    });
  }

  function itemMatches(item) {
    if (state.filters.size === 0) return true;
    if (state.filters.has('__media') && item.isMedia) return true;
    if (item.ext && state.filters.has(item.ext)) return true;
    return false;
  }

  /* ---------- 渲染 ---------- */

  function filteredItems() {
    return state.items.filter(itemMatches);
  }

  function makeItemRow(item) {
    var row = document.createElement('label');
    row.className = 'item';
    row.setAttribute('role', 'listitem');

    var box = document.createElement('input');
    box.type = 'checkbox';
    box.checked = state.checked.has(item.url);
    box.addEventListener('click', function (ev) { ev.stopPropagation(); });
    box.addEventListener('change', function () {
      if (box.checked) state.checked.add(item.url);
      else state.checked.delete(item.url);
      updateToolbar();
    });

    var main = document.createElement('div');
    main.className = 'item-main';

    var nameRow = document.createElement('div');
    nameRow.className = 'item-name';
    var name = document.createElement('span');
    name.textContent = item.name;
    name.title = item.url;
    nameRow.appendChild(name);

    if (item.ext) {
      var b = document.createElement('span');
      b.className = 'badge' + (item.isMedia ? ' media' : '');
      b.textContent = item.ext;
      nameRow.appendChild(b);
    }
    if (item.isMedia && item.tag && item.tag !== 'a') {
      var t = document.createElement('span');
      t.className = 'badge tag';
      t.textContent = '<' + item.tag + '>';
      nameRow.appendChild(t);
    }

    var url = document.createElement('div');
    url.className = 'item-url';
    url.textContent = item.url;

    main.appendChild(nameRow);
    main.appendChild(url);
    row.appendChild(box);
    row.appendChild(main);
    return row;
  }

  function render() {
    var list = els.linkList;
    list.textContent = '';
    var items = filteredItems();
    var media = items.filter(function (it) { return it.isMedia; });
    var others = items.filter(function (it) { return !it.isMedia; });

    function group(title, arr, cls) {
      if (!arr.length) return;
      var gt = document.createElement('div');
      gt.className = 'group-title' + (cls ? ' ' + cls : '');
      gt.textContent = title;
      list.appendChild(gt);
      arr.forEach(function (it) { list.appendChild(makeItemRow(it)); });
    }
    group('疑似媒体 (' + media.length + ')', media, 'media');
    group('其他链接 (' + others.length + ')', others);

    if (!items.length) {
      var empty = document.createElement('div');
      empty.className = 'empty';
      empty.textContent = state.items.length
        ? '没有匹配当前过滤条件的链接'
        : '本页未发现可下载的链接';
      list.appendChild(empty);
    }

    els.footInfo.textContent = '共 ' + state.items.length + ' 条 · 疑似媒体 ' +
      state.items.filter(function (it) { return it.isMedia; }).length + ' 条';
    updateToolbar();
  }

  function updateToolbar() {
    var filtered = filteredItems();
    var allChecked = filtered.length > 0 && filtered.every(function (it) { return state.checked.has(it.url); });
    els.checkAll.checked = allChecked;
    els.checkAll.indeterminate = !allChecked && filtered.some(function (it) { return state.checked.has(it.url); });
    els.selInfo.textContent = '已选 ' + state.checked.size + ' / 过滤后 ' + filtered.length + ' / 共 ' + state.items.length;
    els.btnSend.disabled = state.checked.size === 0;
    els.btnSend.textContent = state.checked.size > 0
      ? '发送所选 (' + state.checked.size + ')'
      : '发送所选到 AFD';
  }

  /* ---------- 动作 ---------- */

  async function sendChecked() {
    var items = state.items.filter(function (it) { return state.checked.has(it.url); });
    if (!items.length) return;
    els.btnSend.disabled = true;
    try {
      await queueSend(items);   // shared.js: 写入 storage.session 并打开发送桥接页
      window.close();
    } catch (e) {
      setStatus('发送失败: ' + (e && e.message ? e.message : e), 'error');
      els.btnSend.disabled = false;
    }
  }

  async function sendAllMedia() {
    state.items.forEach(function (it) { if (it.isMedia) state.checked.add(it.url); });
    render();
    await sendChecked();
  }

  function toggleCheckAll() {
    var filtered = filteredItems();
    if (els.checkAll.checked) {
      filtered.forEach(function (it) { state.checked.add(it.url); });
    } else {
      filtered.forEach(function (it) { state.checked.delete(it.url); });
    }
    render();
  }

  /* ---------- 初始化 ---------- */

  async function init() {
    if (TAB_MODE) {
      document.body.classList.add('tabmode');
      els.headText.textContent = 'AFD: 抓取本页全部链接';
    }
    els.hintBar.classList.remove('hidden');
    els.filterBar.classList.remove('hidden');
    els.toolbar.classList.remove('hidden');

    try {
      var st = await loadSettings();
      state.filterPref = parseExtList(st.filterExts);
    } catch (e) { /* 设置读取失败用默认 */ }

    els.checkAll.addEventListener('change', toggleCheckAll);
    els.mediaChip.addEventListener('click', onChipClick);
    els.btnSend.addEventListener('click', sendChecked);
    els.btnSendMedia.addEventListener('click', sendAllMedia);
    els.btnOptions.addEventListener('click', function () { chrome.runtime.openOptionsPage(); });
    els.btnRefresh.addEventListener('click', function () { run(); });

    await run();
  }

  async function run() {
    setStatus('正在扫描本页链接…');
    els.btnSendMedia.classList.add('hidden');
    try {
      var tab = await resolveTargetTab();
      var res = await scanTab(tab);
      state.items = res.items;
      state.pageHost = '';
      try { state.pageHost = new URL(res.pageUrl).hostname; } catch (e) { /* 忽略 */ }
      buildChips();
      syncChipActive();
      // 默认全选
      state.checked = new Set(state.items.map(function (it) { return it.url; }));
      render();
      els.btnSendMedia.classList.toggle('hidden',
        state.items.filter(function (it) { return it.isMedia; }).length === 0);
      var n = state.items.length;
      var m = state.items.filter(function (it) { return it.isMedia; }).length;
      setStatus('扫描完成: ' + (state.pageHost ? state.pageHost + ' · ' : '') +
        n + ' 条链接' + (m ? '（疑似媒体 ' + m + '）' : ''), 'ok');
    } catch (e) {
      state.items = [];
      state.checked = new Set();
      render();
      var msg = '无法读取此页面：仅支持普通网页（http/https/ftp），浏览器内部页面（chrome://、edge://、商店页等）受安全限制。';
      if (e && e.message === 'no-result') msg = '采集脚本注入失败，请刷新页面后重试。';
      setStatus(msg, 'error');
    }
  }

  init();
})();
