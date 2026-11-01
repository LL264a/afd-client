package main

// app.go — Wails 绑定层: 前端 (WebView2) 通过 window.go.main.App.* 调用。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"os/exec"
	"runtime"

	"git.ll264a.cn/ll264/afd-client/engine"
)

// App: 前端可调用的方法集。
type App struct {
	ctx     context.Context
	manager *engine.Manager
	version string
}

// NewApp: 创建绑定层 (加载配置 + 恢复任务清单)。
func NewApp() (*App, error) {
	m, err := engine.NewManager()
	if err != nil {
		return nil, err
	}
	return &App{manager: m, version: appVersion}, nil
}

func (a *App) startup(ctx context.Context) { a.ctx = ctx }

// Version: 客户端版本号。
func (a *App) Version() string { return a.version }

// Nodes: 探测全部节点 (版本 / 连通性)。
func (a *App) Nodes() []engine.NodeView { return a.manager.Nodes() }

// ListFiles: 列出集群下载根文件。
func (a *App) ListFiles(nodeName string) ([]engine.FileEntry, error) {
	return a.manager.ListFiles(nodeName)
}

// StartTask: 创建多源分段下载任务 (name = 下载根相对路径)。
func (a *App) StartTask(name, outDir string, conns int) (string, error) {
	if outDir == "" {
		outDir = defaultDownloadDir()
	}
	return a.manager.Start(name, outDir, conns)
}

// TaskStates: 全部任务快照 (轮询数据源)。
func (a *App) TaskStates() []engine.TaskView { return a.manager.States() }

// PauseTask: 暂停任务。
func (a *App) PauseTask(id string) { a.manager.Pause(id) }

// ResumeTask: 继续任务。
func (a *App) ResumeTask(id string) { a.manager.Resume(id) }

// RemoveTask: 移除任务 (保留磁盘文件)。
func (a *App) RemoveTask(id string) { a.manager.Remove(id) }

// OpenDir: 资源管理器打开目录。
func (a *App) OpenDir(path string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("explorer", path)
	case "darwin":
		cmd = exec.Command("open", path)
	default:
		cmd = exec.Command("xdg-open", path)
	}
	return cmd.Start()
}

// defaultDownloadDir: 默认下载目录。
func defaultDownloadDir() string {
	switch runtime.GOOS {
	case "windows":
		return `E:\Download`
	case "darwin":
		return expandHome("~/Downloads")
	default:
		return expandHome("~/Downloads")
	}
}

func expandHome(p string) string {
	if len(p) > 1 && p[0] == '~' {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}
