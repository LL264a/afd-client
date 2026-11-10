//go:build windows

package main

// clipboard_windows.go — 剪贴板轮询实现 (user32 纯 syscall, 零依赖)。

import (
	"syscall"
	"time"
	"unsafe"

	"git.ll264a.cn/ll264/afd-client/engine"
)

var (
	moduser32            = syscall.NewLazyDLL("user32.dll")
	procOpenClipboard    = moduser32.NewProc("OpenClipboard")
	procCloseClipboard   = moduser32.NewProc("CloseClipboard")
	procGetClipboardData = moduser32.NewProc("GetClipboardData")
	procGlobalLock       = modkernel32.NewProc("GlobalLock")
	procGlobalUnlock     = modkernel32.NewProc("GlobalUnlock")
)

const cfUnicodeText = 13

// readClipboardOnce: 读一次剪贴板文本 (拿不到锁/空/非文本 → ok=false)。
func readClipboardOnce() (string, bool) {
	if r1, _, _ := procOpenClipboard.Call(0); r1 == 0 {
		return "", false // 其它程序正占着剪贴板, 下轮再说
	}
	defer func() { procCloseClipboard.Call() }()

	h, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return "", false // 空剪贴板或非文本
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return "", false
	}
	defer func() { procGlobalUnlock.Call(h) }()

	// UTF-16 读到 NUL (上限 64K 字符, 防异常剪贴板内容拖死轮询)
	const maxChars = 64 << 10
	buf := make([]uint16, 0, 256)
	for i := 0; i < maxChars; i++ {
		c := *(*uint16)(unsafe.Add(unsafe.Pointer(p), i*2))
		if c == 0 {
			break
		}
		buf = append(buf, c)
	}
	return syscall.UTF16ToString(buf), true
}

// startClipboardWatcherImpl: ~900ms 轮询循环 (设置关了就空转, 开销可忽略)。
func startClipboardWatcherImpl(a *App, onURLs func([]string)) {
	// 基线: 启动时已有的剪贴板内容不触发
	last := ""
	if t, ok := readClipboardOnce(); ok {
		last = t
	}
	go func() {
		for {
			time.Sleep(900 * time.Millisecond)
			// v0.26.4: monitor || auto 任一开启都要监视 —— 兼容升级前已处于
			// "auto=true 但 monitor=false" 脱节状态的存量配置 (勾过"以后直接
			// 添加"但总开关没开), 不做配置迁移也能直接恢复工作
			if appCtx == nil || !(a.manager.ClipboardMonitor() || a.manager.ClipboardAuto()) {
				continue
			}
			t, ok := readClipboardOnce()
			if !ok || t == "" || t == last {
				continue
			}
			last = t
			urls := engine.ExtractURLs(t)
			if len(urls) == 0 {
				continue
			}
			onURLs(urls)
		}
	}()
}
