package main

// app.go — Wails 绑定层: 前端 (WebView2) 通过 window.go.main.App.* 调用。
//
// 模式门控:
//   empty   未添加服务器 — 普通下载器 (游客), 集群接口全部拒绝
//   cluster 已登录 — 解锁文件库 / 多源下载 / 节点显示

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"git.ll264a.cn/ll264/afd-client/engine"
)

const appVersion = "v0.5.0"

// App: 前端可调用的方法集。
type App struct {
	ctx     context.Context
	manager *engine.Manager
}

// NewApp: 创建绑定层 (加载配置 + 恢复任务清单)。会话过期回调挂给前端轮询。
func NewApp() (*App, error) {
	m, err := engine.NewManager()
	if err != nil {
		return nil, err
	}
	a := &App{manager: m}
	m.SetOnUnauthorized(func() {
		if a.ctx != nil {
			// 前端轮询 Session() 也会感知, 这里事件式通知一次
			wailsEventsEmit("session:expired")
		}
	})
	return a, nil
}

func (a *App) startup(ctx context.Context) { a.ctx = ctx; appCtx = ctx }

// Version: 客户端版本号。
func (a *App) Version() string { return appVersion }

// Session: 当前会话状态 (mode: empty=未添加服务器, cluster=已登录)。
func (a *App) Session() engine.SessionView { return a.manager.Session() }

// Unauthorized: 会话是否已过期。
func (a *App) Unauthorized() bool { return a.manager.Unauthorized() }

// Login: 登录面板 (账号密码) → 解锁集群功能。
func (a *App) Login(base, user, pass string) (engine.SessionView, error) {
	v, err := a.manager.Login(base, user, pass)
	if err == nil {
		wailsEventsEmit("session:login")
	}
	return v, err
}

// Logout: 登出 → 回普通下载器。
func (a *App) Logout() { a.manager.Logout(); wailsEventsEmit("session:logout") }

// ListFiles: 列出已登录服务器的下载根文件 (未登录报错)。
func (a *App) ListFiles() ([]engine.FileEntry, error) {
	return a.manager.ListFiles()
}

// StartTask: 集群模式 — 从已登录服务器下载根多源分段下载。
func (a *App) StartTask(name, outDir string, conns int) (string, error) {
	return a.manager.Start(name, outDir, conns)
}

// StartURL: 游客模式 — 粘贴任意 HTTP(S) 直链分段下载。
func (a *App) StartURL(rawURL, outDir string, conns int) (string, error) {
	return a.manager.StartURL(rawURL, outDir, conns)
}

// TaskStates: 全部任务快照 (轮询数据源)。
func (a *App) TaskStates() []engine.TaskView { return a.manager.States() }

// PauseTask: 暂停任务。
func (a *App) PauseTask(id string) { a.manager.Pause(id) }

// ResumeTask: 继续任务 (error 态清错重启)。
func (a *App) ResumeTask(id string) { a.manager.Resume(id) }

// RemoveTask: 移除任务 (保留磁盘文件)。
func (a *App) RemoveTask(id string) { a.manager.Remove(id) }

// ClusterNodes: 已登录服务器自报的集群成员 (仅登录态)。
func (a *App) ClusterNodes() ([]engine.NodeView, error) { return a.manager.ClusterNodes() }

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
	default:
		home, err := os.UserHomeDir()
		if err != nil {
			return "."
		}
		return filepath.Join(home, "Downloads")
	}
}

var _ = errors.New // keep import when unused branches compiled out

// DefaultDir: 默认下载目录 (前端设置/对话框展示)。
func (a *App) DefaultDir() string { return defaultDownloadDir() }

// RememberedURL: 上次用过的服务器地址 (登录页预填; 不是凭据)。
func (a *App) RememberedURL() string { return a.manager.RememberedURL() }

// Disconnect: 断开指定服务器 (v0.5.0)。
func (a *App) Disconnect(idx int) { a.manager.Disconnect(idx) }

// FileLibrary: 各已连接服务器的文件 (同名文件已合并, Sources 列出持有它的服务器)。
func (a *App) FileLibrary() ([]engine.LibraryEntry, error) { return a.manager.FileLibrary() }

// BuildMultiSourceTask: 文件库条目 → 多源下载任务 (所有持有它的服务器成为源)。
func (a *App) BuildMultiSourceTask(name, outDir string, conns int) (string, error) {
	return a.manager.BuildMultiSourceTask(name, outDir, conns)
}

// StartMultiTask: 自定义多源任务 (前端把多行 URL 传上来)。
func (a *App) StartMultiTask(name string, sources []engine.Source, outDir string, conns int) (string, error) {
	return a.manager.StartMultiTask(name, sources, outDir, conns)
}
