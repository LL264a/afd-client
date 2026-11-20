/**
 * options.js —— 设置页：默认目录 / 过滤扩展名 / 发送间隔 / 自动关闭。
 * 全部存 chrome.storage.sync（跨设备同步）。
 */

'use strict';

(function () {
  var els = {};
  ['defaultDir', 'filterExts', 'sendDelayMs', 'autoCloseSec', 'btnSave', 'btnTest', 'saveState']
    .forEach(function (id) { els[id] = document.getElementById(id); });

  var okTimer = null;
  function showSaved(text) {
    els.saveState.textContent = text;
    if (okTimer) clearTimeout(okTimer);
    okTimer = setTimeout(function () { els.saveState.textContent = ''; }, 2500);
  }

  function clampNum(v, min, max, fallback) {
    v = Number(v);
    if (!isFinite(v)) return fallback;
    return Math.min(max, Math.max(min, Math.round(v)));
  }

  async function load() {
    var st = await loadSettings();
    els.defaultDir.value = st.defaultDir || '';
    els.filterExts.value = st.filterExts || '';
    els.sendDelayMs.value = clampNum(st.sendDelayMs, 150, 5000, 800);
    els.autoCloseSec.value = clampNum(st.autoCloseSec, 0, 120, 15);
  }

  async function save() {
    var st = {
      defaultDir: els.defaultDir.value.trim(),
      filterExts: parseExtList(els.filterExts.value).map(function (e) { return e.slice(1); }).join(','),
      sendDelayMs: clampNum(els.sendDelayMs.value, 150, 5000, 800),
      autoCloseSec: clampNum(els.autoCloseSec.value, 0, 120, 15)
    };
    await chrome.storage.sync.set(st);
    await load(); // 回填规范化后的值
    showSaved('已保存 ✓');
  }

  async function sendTest() {
    try {
      await queueSend([{
        url: 'https://example.com/afd-browser-extension-test.zip',
        name: 'afd-extension-test.zip'
      }]);
      showSaved('已打开发送页 ✓');
    } catch (e) {
      showSaved('发送失败: ' + (e && e.message ? e.message : e));
    }
  }

  els.btnSave.addEventListener('click', function () { save().catch(function (e) { showSaved('保存失败: ' + e); }); });
  els.btnTest.addEventListener('click', function () { sendTest().catch(function (e) { showSaved('失败: ' + e); }); });
  load().catch(function () { /* 首次安装无数据，用默认值 */ });
})();
