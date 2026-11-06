package main

// clipboard.go — 剪贴板监视 (跨平台骨架 + 平台实现)。
//
// IDM 的招牌功能: 后台盯着剪贴板, 一旦出现新的下载链接就弹"添加任务"。
// 设计要点:
//   - 首读记基线 —— 启动时剪贴板里已有的内容不弹 (否则每次开客户端都
//     弹一遍历史链接);
//   - 文本级去重 —— 只有文本**变化**时才检测, 自己复制/重复复制不重复弹;
//   - 设置开关 (默认关) + 免确认自动添加开关。

// (提取逻辑在 engine.ExtractURLs — 剪贴板与批量导入共用, 引擎层可测。)

// startClipboardWatcher: 启动平台剪贴板轮询, 检测到链接交给 onURLs。
func startClipboardWatcher(a *App, onURLs func([]string)) {
	startClipboardWatcherImpl(a, onURLs)
}

// handleClipboardURLs: 链接处理策略 —— 自动添加模式直接建任务,
// 否则把链接抛给前端弹确认框 (批量导入对话框)。
func handleClipboardURLs(a *App, urls []string) {
	if a.manager.ClipboardAuto() {
		added, failed := 0, 0
		for _, u := range urls {
			if _, err := a.manager.StartURL(u, "", 8); err != nil {
				failed++
				continue
			}
			added++
		}
		if added > 0 {
			wailsEventsEmitData("clipboard:auto-added", urls)
			_ = failed
		}
		return
	}
	wailsEventsEmitData("clipboard:urls", urls)
}
