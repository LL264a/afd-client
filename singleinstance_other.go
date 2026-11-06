//go:build !windows

package main

// singleinstance_other.go — 非 Windows 平台无单实例守卫 (客户端面向 Windows)。

import "context"

func acquireSingleInstance() bool { return true }

func watchSecondInstance(ctx context.Context) {}
