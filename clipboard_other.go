//go:build !windows

package main

// clipboard_other.go — 非 Windows 平台不监视剪贴板 (客户端面向 Windows)。

func startClipboardWatcherImpl(a *App, onURLs func([]string)) {}
