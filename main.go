package main

// main.go — AFD 客户端桌面入口 (Wails v2: Go 后端 + WebView2 壳)。
//
// v0.10.0 起: 托盘常驻 + 关窗询问 —— 点窗口 × 不再直接退出进程,
// 下载继续 (OnBeforeClose 见 app.go; 托盘见 tray.go)。

import (
	"embed"
	"fmt"
	"os"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"

	"git.ll264a.cn/ll264/afd-client/engine"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	// v0.37.3: 自动升级的替换器模式 —— 独立进程, 等旧客户端退出后把新版
	// 换到原位并拉起它。这个模式不进 GUI、不占单实例锁, 纯文件操作。
	if len(os.Args) > 1 && os.Args[1] == "-update-helper" {
		os.Exit(engine.RunUpdateHelper(os.Args[1:]))
	}

	// v0.36.3: 命令行请求 (IDM 同款 /d /p /f /a /n) —— 已有实例在跑时经
	// IPC 转发给首实例; 否则作为首实例的启动请求 (startup 后下发前端,
	// 见 app.startup 的 "frontend:ready" 监听)。
	cliReq := loadCliRequest()
	// 单实例守卫: 已有实例在跑 → 转发请求/唤窗, 自己退出
	if !acquireSingleInstance(cliReq) {
		return
	}

	// v0.37.3: 自动升级 —— 上次退出时下载好的新版 (已验签) 在这里上位。
	// 替换器是独立进程; 本进程启动它后就退出, 由替换器完成替换并拉起新版。
	if installed, err := engine.InstallPendingUpdate(); err != nil {
		fmt.Println("自动升级失败:", err)
	} else if installed {
		return // 替换器会拉起新版, 本进程无事可做
	}

	// v0.37.9: 清理陈旧的升级备份 (.old) —— 执行替换的是旧版客户端自己,
	// 新版里的清理逻辑没参与那次替换, 所以由新版启动时来收拾。
	engine.CleanupStaleBackup()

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
