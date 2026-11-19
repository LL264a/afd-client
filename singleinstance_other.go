//go:build !windows

package main

// singleinstance_other.go — 非 Windows 平台无单实例守卫 (客户端面向 Windows)。
// 命令行请求仅在首实例启动时直接生效 (无转发通道)。

import "context"

func acquireSingleInstance(req *CLIRequest) bool { return true }

func watchSecondInstance(app *App, ctx context.Context) {}
