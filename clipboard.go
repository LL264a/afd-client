package main

// clipboard.go — 剪贴板监视 (跨平台骨架 + 平台实现)。
//
// IDM 的招牌功能: 后台盯着剪贴板, 一旦出现新的下载链接就弹"添加任务"。
// 设计要点:
//   - 首读记基线 —— 启动时剪贴板里已有的内容不弹 (否则每次开客户端都
//     弹一遍历史链接);
//   - 文本级去重 —— 只有文本**变化**时才检测, 自己复制/重复复制不重复弹;
//   - 设置开关 (默认关) + 免确认自动添加开关。

import (
	"strings"
	"time"
)

// (提取逻辑在 engine.ExtractURLs — 剪贴板与批量导入共用, 引擎层可测。)

// startClipboardWatcher: 启动平台剪贴板轮询, 检测到链接交给 onURLs。
func startClipboardWatcher(a *App, onURLs func([]string)) {
	startClipboardWatcherImpl(a, onURLs)
}

// lastEmittedURLs / lastEmitAt: v0.34.1 按**提取出的链接列表**去重 (调用方
// 单 goroutine 串行, 无需加锁)。
//
// 旧版只按原始文本去重: 同一批链接换个措辞再复制 (裸链接 ↔ 带说明文字)
// 文本变了、链接没变 → 对话框再次弹出, 用户刚点过下载又被挡在前面。
// 10 秒窗口内的同列表重复 → 静默; 超过窗口的同列表复制视为用户主动
// 重复制 → 照常弹 (已在下载中的链接由前端转成"定位任务"提示, 不弹框)。
var (
	lastEmittedURLs string
	lastEmitAt      time.Time
)

// handleClipboardURLs: 剪贴板检测到链接的处理 (v0.29.0, IDM 同款语义)。
//
// 一律把链接抛给前端弹「添加下载任务」框 —— 单链接弹确认框 (预填文件名/
// 大小, 点「开始下载」才创建), 多链接弹批量勾选列表。**没有静默自动下载**:
// 复制 ≠ 下载, 不点开始一个字节都不跑 (用户流量场景红线)。
func handleClipboardURLs(a *App, urls []string) {
	key := strings.Join(urls, "\n")
	if key == lastEmittedURLs && time.Since(lastEmitAt) < 10*time.Second {
		return
	}
	lastEmittedURLs = key
	lastEmitAt = time.Now()
	wailsEventsEmitData("clipboard:urls", urls)
}
