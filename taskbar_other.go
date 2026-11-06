//go:build !windows

package main

// taskbar_other.go — 非 Windows 无任务栏进度条。

func taskbarTick(anyDown, anyQueued, anyPaused bool, done, total uint64) {}
