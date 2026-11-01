package main

// main.go — AFD 客户端桌面入口 (Wails v2: Go 后端 + WebView2 壳)。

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

// appCtx: Wails 上下文 (事件广播用)。


func main() {
	app, err := NewApp()
	if err != nil {
		fmt.Println("初始化失败:", err)
		return
	}
	err = wails.Run(&options.App{
		Title:            "AFD 客户端",
		Width:            1120,
		Height:           720,
		MinWidth:         900,
		MinHeight:        600,
		AssetServer:      &assetserver.Options{Assets: assets},
		BackgroundColour: &options.RGBA{R: 11, G: 14, B: 19, A: 255},
		OnStartup:        app.startup,
		Bind:             []interface{}{app},
		Windows: &windows.Options{
			Theme: windows.Dark,
		},
	})
	if err != nil {
		fmt.Println("运行失败:", err)
	}
}
