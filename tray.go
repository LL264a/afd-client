package main

// tray.go — 系统托盘常驻 (关窗不退出, 下载不停)。
//
// 托盘是「关窗 ≠ 退出」方案的另一半: OnBeforeClose 负责把窗口藏起来,
// 这里负责收尾 —— 打开窗口 / 暂停全部 / 继续全部 / 退出, 以及
// 下载中(彩色)/空闲(灰色) 两态图标与速度 tooltip。
//
// 图标来源: build/icon-src/tray_{color,gray}.ico (由 mkico 从 appicon.png
// 生成, 16~64 BMP 条目 + 256 PNG 条目)。设计稿与再生成见 build/icon-src/。

import (
	_ "embed"
	"fmt"
	"sync/atomic"
	"time"

	"fyne.io/systray"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed build/icon-src/tray_color.ico
var trayIconColor []byte

//go:embed build/icon-src/tray_gray.ico
var trayIconGray []byte

var (
	trayStarted atomic.Bool
)

// startTray: 启动托盘 (Wails 主循环占着主线程, systray 自带消息循环
// 放 goroutine 跑 —— Windows 上两套消息循环互不干扰)。
func startTray(a *App) {
	trayStarted.Store(true)
	go systray.Run(func() { onTrayReady(a) }, func() {})
}

// stopTray: 进程退出前收掉托盘图标 (wails.Run 返回后调)。
func stopTray() {
	if trayStarted.Load() {
		systray.Quit()
	}
}

func onTrayReady(a *App) {
	systray.SetIcon(trayIconColor)
	systray.SetTooltip("AFD 客户端")
	// 单击/双击托盘图标 → 唤起主窗口 (Windows 惯例)
	systray.SetOnTapped(func() { showMainWindow() })

	mShow := systray.AddMenuItem("打开主窗口", "显示主窗口")
	mPause := systray.AddMenuItem("暂停全部", "暂停所有下载中的任务")
	mResume := systray.AddMenuItem("继续全部", "继续所有暂停/失败的任务")
	systray.AddSeparator()
	mExit := systray.AddMenuItem("退出", "结束客户端 (停止全部下载)")

	go func() {
		for range mShow.ClickedCh {
			showMainWindow()
		}
	}()
	go func() {
		for range mPause.ClickedCh {
			a.manager.PauseAll()
		}
	}()
	go func() {
		for range mResume.ClickedCh {
			a.manager.ResumeAll()
		}
	}()
	go func() {
		for range mExit.ClickedCh {
			a.quitConfirmed.Store(true) // 让 OnBeforeClose 放行
			if appCtx != nil {
				wailsruntime.Quit(appCtx)
			} else {
				systray.Quit()
			}
		}
	}()

	go trayStateLoop(a)
}

// showMainWindow: 把主窗口从托盘里唤回来 (取消最小化 + 显示 + 前台)。
func showMainWindow() {
	if appCtx == nil {
		return
	}
	wailsruntime.WindowUnminimise(appCtx)
	wailsruntime.WindowShow(appCtx)
}

// trayStateLoop: 每 2 秒刷一次 tooltip / 两态图标 / 任务栏进度条。
// 下载中 = 彩色箭头 + 任务栏绿色进度; 空闲/暂停 = 灰色箭头。
func trayStateLoop(a *App) {
	wasActive := true
	for {
		if appCtx == nil {
			return
		}
		states := a.manager.States()
		active, speed := 0, 0.0
		anyDown, anyQueued, anyPaused := false, false, false
		var doneSum, totalSum uint64
		for _, s := range states {
			switch s.Status {
			case "down":
				active++
				anyDown = true
				speed += s.Speed
				totalSum += uint64(s.Size)
				doneSum += uint64(s.Done)
			case "queued":
				active++
				anyQueued = true
			case "paused":
				anyPaused = true
			}
		}
		tip := fmt.Sprintf("AFD 客户端 %s", appVersion)
		if active > 0 {
			tip += fmt.Sprintf(" — %d 个任务 · %.1f MB/s", active, speed)
		} else {
			tip += " — 空闲"
		}
		systray.SetTooltip(tip)
		nowActive := active > 0
		if nowActive != wasActive {
			if nowActive {
				systray.SetIcon(trayIconColor)
			} else {
				systray.SetIcon(trayIconGray)
			}
			wasActive = nowActive
		}
		// 任务栏图标进度条 (ITaskbarList3; 非 Windows/初始化失败自动空转)
		taskbarTick(anyDown, anyQueued, anyPaused, doneSum, totalSum)
		time.Sleep(2 * time.Second)
	}
}
