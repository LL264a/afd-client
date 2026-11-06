package main

// main.go — AFD 客户端桌面入口 (Wails v2: Go 后端 + WebView2 壳)。
//
// v0.10.0 起: 托盘常驻 + 关窗询问 —— 点窗口 × 不再直接退出进程,
// 下载继续 (OnBeforeClose 见 app.go; 托盘见 tray.go)。

import (
	"embed"
	"fmt"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	// 单实例守卫: 已有实例在跑 → 通知它唤窗, 自己退出
	if !acquireSingleInstance() {
		return
	}
	app, err := NewApp()
	if err != nil {
		fmt.Println("初始化失败:", err)
		return
	}
	startTray(app)
	err = wails.Run(&options.App{
		Title:            "AFD 客户端",
		Width:            1120,
		Height:           720,
		MinWidth:         900,
		MinHeight:        600,
		AssetServer:      &assetserver.Options{Assets: assets},
		BackgroundColour: &options.RGBA{R: 11, G: 14, B: 19, A: 255},
		OnStartup:        app.startup,
		OnBeforeClose:    app.beforeClose, // 关窗 ≠ 退出: 询问/缩托盘 (见 app.go)
		Bind:             []interface{}{app},
		Windows: &windows.Options{
			Theme: windows.Dark,
		},
	})
	if err != nil {
		fmt.Println("运行失败:", err)
	}
	// 主循环退出后收掉托盘图标, 进程干净结束
	stopTray()
}
