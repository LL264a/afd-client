// patch_v252.js — v0.25.2: 批量导入创建卡死修复
const fs = require('fs');
const ok = (l, c) => { if (!c) { console.log('MISS: ' + l); process.exit(1); } };

// ---- ① StartURLBatch 并发 8 路 ----
let s = fs.readFileSync('engine/engine.go', 'utf8');
ok('batch', s.includes('func (m *Manager) StartURLBatch(urls []string, outDir string, conns int) []BatchResult {'));
const batchOld = `func (m *Manager) StartURLBatch(urls []string, outDir string, conns int) []BatchResult {
	out := make([]BatchResult, 0, len(urls))
	for _, u := range urls {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		r := BatchResult{URL: u}
		id, err := m.StartURL(u, outDir, conns)
		if err != nil {
			r.Err = errText(err)
		} else {
			r.ID = id
		}
		out = append(out, r)
	}
	return out
}`;
const batchNew = `func (m *Manager) StartURLBatch(urls []string, outDir string, conns int) []BatchResult {
	// v0.25.2: 并发 8 路创建 (旧版串行逐条同步探测, 慢链路下 56 条 =
	// 前端卡 18 分钟无任何任务出现)。结果按入参顺序回填。
	out := make([]BatchResult, len(urls))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, u := range urls {
		u = strings.TrimSpace(u)
		out[i] = BatchResult{URL: u}
		if u == "" {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, u string) {
			defer wg.Done()
			<-sem
			r := BatchResult{URL: u}
			id, err := m.StartURL(u, outDir, conns)
			if err != nil {
				r.Err = errText(err)
			} else {
				r.ID = id
			}
			out[i] = r
		}(i, u)
	}
	wg.Wait()
	return out
}`;
s = s.replace(batchOld, batchNew);

// ---- ② startMulti: probe 全失败 → 降级单流 size=0 建任务 (不再直接报错) ----
ok('probe-fail', s.includes('if len(ok) == 0 {'));
const pfOld = s.match(/if len\(ok\) == 0 \{[\s\S]*?\n\t\}/);
ok('probe-fail-body', pfOld);
const pfNew = `if len(ok) == 0 {
		// v0.25.2: 探测全失败 (慢链路超时/防盗链) → 降级单流 size 未知建任务,
		// 不再直接报错 —— 批量导入点下载就必须有任务出现, 下载期再重试。
		for i := range sources {
			if sources[i].Kind == "url" {
				sources[i].Headers = map[string]string{}
			}
		}
		return m.createTask(name, relPath, sources, outDir, conns, 0, true, policy, "", startAt, nil)
	}`;
s = s.replace(pfOld[0], pfNew);

// ---- ③ stream 任务 size=0 的完成判定 ----
ok('status', s.includes('if (t.size > 0 && done >= t.size) || (len(t.hls) > 0 && allDone) {'));
s = s.replace('if (t.size > 0 && done >= t.size) || (len(t.hls) > 0 && allDone) {',
  'if (t.size > 0 && done >= t.size) || (len(t.hls) > 0 && allDone) || (t.stream && t.size == 0) {');
fs.writeFileSync('engine/engine.go', s);

// ---- ④ streamWorker 成功时 size=0 也要有 chunks 记账 (status 判定依赖) ----
t = fs.readFileSync('engine/task.go', 'utf8');
ok('sw-done', t.includes('t.mu.Lock()\n\t\t\tfor i := range t.chunks {\n\t\t\t\tt.chunks[i].done = true\n\t\t\t\tt.chunks[i].by = label\n\t\t\t}\n\t\t\tt.mu.Unlock()'));
// streamWorker chunks 为空时补一个占位 chunk 让 status 的 stream 判定有依据
ok('sw-embers', t.includes('func (t *task) streamWorker(m *Manager, cl *Client, gen int) {'));
t = t.replace('func (t *task) streamWorker(m *Manager, cl *Client, gen int) {',
  'func (t *task) streamWorker(m *Manager, cl *Client, gen int) {\n\tt.mu.Lock()\n\tif len(t.chunks) == 0 {\n\t\tt.chunks = []chunk{{start: 0, end: 0}} // size 未知单流: 占位段供完成记账\n\t}\n\tt.mu.Unlock()');
fs.writeFileSync('engine/task.go', t);

// ---- ⑤ streamWorker 单流失败自动重试已有; size=0 的 done 记账 ----
// streamWorker 成功路径 recordSuccess 用的 doneBytes —— 保持

// ---- ⑥ 前端 batch-ok: 立即关框 toast, 后台创建 ----
let fe = fs.readFileSync('frontend/dist/app.js', 'utf8');
ok('fe-ok', fe.includes('const results = await App.StartURLBatch(urls, saveDir, 8);'));
const feOld = fe.match(/try \{\n    const results = await App\.StartURLBatch\(urls, saveDir, 8\);[\s\S]*?\n  \} catch \(err\) \{ toast\("批量导入失败: " \+ err\); \}/);
ok('fe-ok-body', feOld);
const feNew = `  const n = urls.length;
  $("#batch-dlg").hidden = true;
  showView("dl");
  toast("正在创建 " + n + " 个任务… (慢链路下探测可能要一会儿)");
  batchProbeSeq++;
  App.StartURLBatch(urls, saveDir, 8).then(results => {
    const fail = results.filter(r => r.err);
    toast("已创建 " + (results.length - fail.length) + " / " + results.length + " 个任务" +
      (fail.length ? " · " + fail.length + " 个失败 (链路超时)" : ""));
    if ($("#batch-auto").checked) {
      try { App.SetClipboardAuto(true); } catch (e) {}
    }
    pollTasks();
  }).catch(err => { toast("批量导入失败: " + err); });
  await pollTasks();`;
fe = fe.replace(feOld[0], feNew);
// batch-ok 尾部旧的关框/清场逻辑去掉 (上面已前置) —— 旧块内还有一段:
ok('fe-old-tail', fe.includes('    batchProbeSeq++;\n    $("#batch-dlg").hidden = true;\n    showView("dl");\n    await pollTasks();\n  } catch (err)'));
fe = fe.replace('    batchProbeSeq++;\n    $("#batch-dlg").hidden = true;\n    showView("dl");\n    await pollTasks();\n  } catch (err) { toast("批量导入失败: " + err); }',
  '  } catch (err) { toast("批量导入失败: " + err); }');
fs.writeFileSync('frontend/dist/app.js', fe);

console.log('V252 OK');
