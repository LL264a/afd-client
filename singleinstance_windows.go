//go:build windows

package main

// singleinstance_windows.go — 单实例守卫。
//
// 第二次双击 afd-client.exe 的体验: 不再开出第二个窗口 (两份实例抢同一份
// 任务清单/断点文件), 而是唤起已有实例的主窗口 —— IDM 同款行为。
//
// v0.36.3: 通道升级为 IDM 同款命令行交付 —— 次实例发 "show" (仅唤窗) 或
// "add\t<CLIRequest JSON>" (命令行下载请求), 首实例监听后经 Wails 事件
// 交付前端 (静默=直接建任务, 非静默=预填对话框)。
//
// 实现: 命名互斥量判重 + 本地回环端口当激活信号 (首实例监听, 次实例
// 发一行后退出)。端口只绑 127.0.0.1, 被其它应用占用时放弃"唤起"
// 功能 (判重仍由互斥量兜底), 不影响正常运行。

import (
	"bufio"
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
	modkernel32      = syscall.NewLazyDLL("kernel32.dll")
	procCreateMutexW = modkernel32.NewProc("CreateMutexW")
)

// acquireSingleInstance: true = 我是首实例 (继续启动);
// false = 已有实例 (已转发本进程的命令行请求/唤窗信号, 调用方应立即退出)。
func acquireSingleInstance(req *CLIRequest) bool {
	name, err := syscall.UTF16PtrFromString(`Local\AFD-Client-v1`)
	if err != nil {
		return true
	}
	h, _, callErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(name)))
	_ = h
	if callErr == syscall.Errno(183) { // ERROR_ALREADY_EXISTS
		notifyRunningInstance(req)
		return false
	}
	return true
}

// notifyRunningInstance: 向首实例转发 —— 命令行请求 (add) 或唤窗信号 (show)。
func notifyRunningInstance(req *CLIRequest) {
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+singleInstancePort, time.Second)
	if err != nil {
		return
	}
	defer c.Close()
	_, _ = c.Write([]byte(cliIpcMessage(req) + "\n"))
}

// watchSecondInstance: 首实例监听次实例信号 → 唤窗 / 交付命令行请求。
// 交付走 Wails 事件 "cli:add" (前端 handleCliRequest; 静默请求不唤窗 ——
// IDM 同款, 托盘继续后台添加)。
// v0.36.3: 绑定重试 —— 换实例时旧监听套接字可能还在 TIME_WAIT, 立即绑定
// 会失败 → 命令行转发全丢。共重试 ~5s, 仍失败才放弃 (判重由互斥量兜底)。
func watchSecondInstance(app *App, ctx context.Context) {
	var ln net.Listener
	for i := 0; i < 10; i++ {
		var err error
		ln, err = net.Listen("tcp", "127.0.0.1:"+singleInstancePort)
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
	if ln == nil {
		return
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
				sc := bufio.NewScanner(conn)
				sc.Buffer(make([]byte, 4<<10), 64<<10)
				if !sc.Scan() {
					return
				}
				line := strings.TrimSpace(sc.Text())
				if req := parseCliIpcMessage(line); req != nil {
					// v0.37.0: **先交付再唤窗** —— 旧版先同步 WindowShow,
					// 非静默请求 (弹确认框) 的唤窗在 WebView2 下会阻塞住这条
					// IPC 处理协程 → 后续 EventsEmit 永远不执行 → 命令行/
					// 协议唤起"没反应"。交付与唤窗解耦: 先 emit (前端开对话框),
					// 唤窗丢独立协程 (卡住也不影响交付)。
					cliDeliver(*req, func(r CLIRequest) {
						if ctx != nil {
							wailsruntime.EventsEmit(ctx, "cli:add", r)
						}
					})
					if !req.Silent && ctx != nil {
						go func() {
							wailsruntime.WindowUnminimise(ctx)
							wailsruntime.WindowShow(ctx)
						}()
					}
					return
				}
				if line == "show" && ctx != nil {
					wailsruntime.WindowUnminimise(ctx)
					wailsruntime.WindowShow(ctx)
				}
			}()
		}
	}()
}
