// ---- 批量导入 (v0.21.0, IDM 剪贴板批量下载): 粘贴文本 → 提取链接 →
// 勾选列表 (逐条探测大小/类型) → 类型过滤 → 批量下载勾选项 ----

// batchItems: 解析出的待选列表 [{url, name, ext, size, checked, probing}]
// batchFilter: 当前类型过滤 (null = 全部); 探测完成后聚合出扩展名 chips
let batchItems = [], batchFilter = null, batchProbeSeq = 0;

// extractURLs: 从任意文本提取 http(s) 链接 —— 段落/聊天记录/文档整段
// 粘贴也行; 断点按常见边界字符 (引号/尖括号/中文标点/空白) 截断。
function extractURLs(text) {
  const re = /https?:\/\/[^\s"'<>()\[\]{}\\^`|,;]+/g;
  const out = [];
  const seen = new Set();
  let m;
  while ((m = re.exec(text)) !== null) {
    let u = m[0].replace(/[。，、；：！？）》】”’]+$/, ""); // 尾部中文标点
    if (u.endsWith(".") || u.endsWith("。")) u = u.slice(0, -1);
    if (u.length > 8 && !seen.has(u)) { seen.add(u); out.push(u); }
  }
  return out;
}

// fileNameOf: 从 URL 推断文件名 (解码 path 末段; 空回退 host)
function fileNameOf(u) {
  try {
    const p = new URL(u).pathname.split("/").filter(Boolean).pop() || "";
    const d = decodeURIComponent(p);
    return d && d.length <= 120 ? d : new URL(u).host;
  } catch (e) { return u; }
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
  batchItems = []; batchFilter = null; batchProbeSeq++;
  $("#batch-title").textContent = prefill ? "检测到剪贴板链接" : "批量导入下载";
  $("#batch-urls").value = prefill ? prefill.join("\n") : "";
  $("#batch-input-zone").hidden = false;
  $("#batch-list-zone").hidden = true;
  $("#batch-reparse").hidden = true;
  $("#batch-ok").textContent = "批量下载";
  updateBatchCount();
  $("#batch-dlg").hidden = false;
  // 剪贴板预填的已经是独立 URL 列表 → 自动解析进勾选列表 (IDM 同款体验)
  if (prefill && prefill.length) batchParse();
}
$("#btn-batch").addEventListener("click", () => openBatch(null));

function updateBatchCount() {
  $("#batch-count").textContent = extractURLs($("#batch-urls").value).length + " 条";
}
$("#batch-urls").addEventListener("input", updateBatchCount);

// batchParse: textarea 文本 → 勾选列表 + 启动异步探测
function batchParse() {
  const urls = extractURLs($("#batch-urls").value);
  if (!urls.length) { toast("文本里没有 http/https 链接"); return; }
  batchItems = urls.map(u => ({
    url: u, name: fileNameOf(u), ext: extOf(u),
    size: null, checked: true, probing: true,
  }));
  batchFilter = null;
  $("#batch-input-zone").hidden = true;
  $("#batch-list-zone").hidden = false;
  $("#batch-reparse").hidden = false;
  $("#batch-ok").textContent = "下载勾选项";
  renderBatchList();
  startBatchProbe(++batchProbeSeq);
}

$("#batch-reparse").addEventListener("click", () => {
  $("#batch-input-zone").hidden = false;
  $("#batch-list-zone").hidden = true;
  $("#batch-reparse").hidden = true;
  $("#batch-ok").textContent = "批量下载";
  batchItems = []; batchFilter = null;
});

// startBatchProbe: 并发 4 路逐条探测大小 (ProbeURL), 完成一条刷新一条
async function startBatchProbe(seq) {
  const CONC = 4;
  let cursor = 0;
  const worker = async () => {
    while (cursor < batchItems.length) {
      if (seq !== batchProbeSeq) return; // 对话框重开/重解析 → 作废
      const it = batchItems[cursor++];
      try {
        const p = await App.ProbeURL(it.url);
        it.size = p.size > 0 ? p.size : 0;
        const pn = p.name && p.name !== "" ? p.name : it.name;
        it.name = pn;
        it.ext = extOf(pn) || it.ext;
      } catch (e) { it.size = 0; }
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

// visibleBatch: 过滤只收窄显示, 勾选状态独立保留
function visibleBatch() {
  return batchFilter === null ? batchItems : batchItems.filter(it => (it.ext || "其它") === batchFilter);
}

function renderBatchList() {
  renderBatchFilters();
  const picked = batchItems.filter(it => it.checked).length;
  $("#batch-picked").textContent = `已选 ${picked}/${batchItems.length}`;
  $("#batch-list").innerHTML = visibleBatch().map(it => `
    <label style="display:flex;gap:8px;align-items:center;padding:5px 8px;border-radius:var(--r-sm);cursor:pointer">
      <input type="checkbox" data-burl="${esc(it.url)}" ${it.checked ? "checked" : ""} style="accent-color:var(--brand);flex:none">
      <span style="flex:1;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${esc(it.name)}</span>
      ${it.probing ? '<span style="color:var(--muted);font-size:11px;flex:none">探测中…</span>'
        : it.size > 0 ? `<span style="color:var(--muted);font-size:11px;flex:none">${fmtSize(it.size)}</span>`
        : '<span style="color:var(--muted);font-size:11px;flex:none">大小未知</span>'}
      ${it.ext ? `<span class="pill" style="flex:none">${esc(it.ext)}</span>` : ""}
    </label>`).join("") || '<div style="padding:14px;text-align:center;color:var(--muted);font-size:12px">当前过滤下没有文件</div>';
}

$("#batch-list").addEventListener("change", (e) => {
  const cb = e.target.closest("[data-burl]");
  if (!cb) return;
  const it = batchItems.find(x => x.url === cb.dataset.burl);
  if (it) it.checked = cb.checked;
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

$("#batch-cancel").addEventListener("click", () => { batchProbeSeq++; $("#batch-dlg").hidden = true; });
$("#batch-ok").addEventListener("click", async () => {
  // 列表模式: 只下载勾选项; 输入模式 (未解析): 全量提交 (旧行为兜底)
  let urls;
  if (batchItems.length) {
    urls = batchItems.filter(it => it.checked).map(it => it.url);
    if (!urls.length) { toast("请先勾选要下载的文件"); return; }
  } else {
    urls = batchURLs();
    if (!urls.length) { toast("请先粘贴下载链接 (http/https)"); return; }
  }
  try {
    const results = await App.StartURLBatch(urls, saveDir, 8);
    const fail = results.filter(r => r.err);
    toast("已创建 " + (results.length - fail.length) + " 个任务" + (fail.length ? " · " + fail.length + " 个失败" : ""));
    if ($("#batch-auto").checked) {
      try { await App.SetClipboardAuto(true); } catch (e) {}
    }
    batchProbeSeq++;
    $("#batch-dlg").hidden = true;
    showView("dl");
    await pollTasks();
  } catch (err) { toast("批量导入失败: " + err); }
});

function batchURLs() {
  return $("#batch-urls").value.split(/\n/).map(s => s.trim()).filter(s => /^https?:\/\//.test(s));
}
