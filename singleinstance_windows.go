//go:build windows

package main

// singleinstance_windows.go — 单实例守卫。
//
// 第二次双击 afd-client.exe 的体验: 不再开出第二个窗口 (两份实例抢同一份
// 任务清单/断点文件), 而是唤起已有实例的主窗口 —— IDM 同款行为。
//
// 实现: 命名互斥量判重 + 本地回环端口当激活信号 (首实例监听, 次实例
// 发 "show" 后退出)。端口只绑 127.0.0.1, 被其它应用占用时放弃"唤起"
// 功能 (判重仍由互斥量兜底), 不影响正常运行。

import (
	"context"
	"net"
	"strings"
	"syscall"
	"time"
	"unsafe"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const singleInstancePort = "46925"

var (
	modkernel32     = syscall.NewLazyDLL("kernel32.dll")
	procCreateMutexW = modkernel32.NewProc("CreateMutexW")
)

// acquireSingleInstance: true = 我是首实例 (继续启动);
// false = 已有实例 (已通知它唤窗, 调用方应立即退出)。
func acquireSingleInstance() bool {
	name, err := syscall.UTF16PtrFromString(`Local\AFD-Client-v1`)
	if err != nil {
		return true
	}
	h, _, callErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(name)))
	_ = h
	if callErr == syscall.Errno(183) { // ERROR_ALREADY_EXISTS
		notifyRunningInstance()
		return false
	}
	return true
}

// notifyRunningInstance: 告诉首实例 "有人想开窗口"。
func notifyRunningInstance() {
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+singleInstancePort, time.Second)
	if err != nil {
		return
	}
	defer c.Close()
	_, _ = c.Write([]byte("show\n"))
}

// watchSecondInstance: 首实例监听激活信号 → 主窗口唤到前台。
func watchSecondInstance(ctx context.Context) {
	ln, err := net.Listen("tcp", "127.0.0.1:"+singleInstancePort)
	if err != nil {
		return // 端口被其它应用占用: 放弃唤起功能, 不影响运行
	}
	go func() {
		defer ln.Close()
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetReadDeadline(time.Now().Add(time.Second))
				var buf [16]byte
				n, _ := conn.Read(buf[:])
				if strings.TrimSpace(string(buf[:n])) == "show" && ctx != nil {
					wailsruntime.WindowUnminimise(ctx)
					wailsruntime.WindowShow(ctx)
				}
			}()
		}
	}()
}
