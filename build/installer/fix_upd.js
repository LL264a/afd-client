// fix_upd.js — 修复 app.js 里被 bash 转义破坏的更新按钮块
const fs = require('fs');
let s = fs.readFileSync('frontend/dist/app.js', 'utf8');
const start = s.indexOf('    const ub = ;');
if (start < 0) { console.log('MISS-broken'); process.exit(1); }
// 找坏块结束: 到 $("#btn-tasks-import") 之前
const end = s.indexOf('    $("#btn-tasks-import").addEventListener', start);
if (end < 0) { console.log('MISS-end'); process.exit(1); }
const fixed = [
  '    const ub = $("#btn-update-check");',
  '    if (ub && !ub.dataset.bound) {',
  '      ub.dataset.bound = "1";',
  '      ub.addEventListener("click", async () => {',
  '        const info = $("#update-info");',
  '        info.textContent = "检查中…";',
  '        try {',
  '          const r = await App.CheckUpdate();',
  '          if (!r.has_update) { info.textContent = "已是最新版本 (" + r.current + ")"; return; }',
  '          info.textContent = "发现新版 " + r.latest + " — 下载中…";',
  '          const p = await App.DownloadUpdate(r.asset_url);',
  '          info.textContent = "已下载到 " + p + " — 关闭客户端后把它改名为 afd-client.exe 即完成更新";',
  '          toast("更新已下载, 关闭客户端后替换");',
  '        } catch (e) { info.textContent = "检查失败: " + e; }',
  '      });',
  '    }',
  '',
  '',
].join('\n');
s = s.slice(0, start) + fixed + s.slice(end);
fs.writeFileSync('frontend/dist/app.js', s);
console.log('FIXED');
