package main

// app.go — Wails 绑定层: 前端 (WebView2) 通过 window.go.main.App.* 调用。
//
// 模式门控:
//   empty   未添加服务器 — 普通下载器 (游客), 集群接口全部拒绝
//   cluster 已登录 — 解锁文件库 / 多源下载 / 节点显示

import (
	"context"
	"os/exec"
	"runtime"
	"strings"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"git.ll264a.cn/ll264/afd-client/engine"
)

const appVersion = "v0.9.0"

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

// Disconnect: 断开指定服务器 (按地址)。
func (a *App) Disconnect(base string) { a.manager.Disconnect(base) }

// ListFiles: 列出已登录服务器的下载根文件 (未登录报错)。
func (a *App) ListFiles() ([]engine.FileEntry, error) {
	return a.manager.ListFiles()
}

// FileLibrary: 已连接服务器的文件 (同名文件已合并; relPath 非空 = 子目录)。
func (a *App) FileLibrary(relPath string) (engine.LibraryView, error) {
	return a.manager.FileLibrary(relPath)
}

// StartTask: 集群模式 — 从已登录服务器下载根多源分段下载。
func (a *App) StartTask(name, outDir string, conns int) (string, error) {
	return a.manager.Start(name, outDir, conns)
}

// StartURL: 游客模式 — 粘贴任意 HTTP(S) 直链分段下载。
func (a *App) StartURL(rawURL, outDir string, conns int) (string, error) {
	return a.manager.StartURL(rawURL, outDir, conns)
}

// StartMultiTask: 自定义多源任务 (前端把多行 URL 传上来)。
func (a *App) StartMultiTask(name string, sources []engine.Source, outDir string, conns int) (string, error) {
	return a.manager.StartMultiTask(name, sources, outDir, conns)
}

// BuildMultiSourceTask: 文件库条目 → 多源下载任务 (所有持有该文件的服务器成为源)。
func (a *App) BuildMultiSourceTask(relPath, outDir string, conns int) (string, error) {
	return a.manager.BuildMultiSourceTask(relPath, outDir, conns)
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

// DefaultDir: 当前生效的下载目录。
func (a *App) DefaultDir() string { return a.manager.DownloadDir() }

// ChooseDir: 弹出目录选择框 (原生对话框), 取消返回空串。
func (a *App) ChooseDir() (string, error) {
	if a.ctx == nil {
		return "", nil
	}
	dir, err := wailsruntime.OpenDirectoryDialog(a.ctx, wailsruntime.OpenDialogOptions{
		Title:            "选择下载目录",
		DefaultDirectory: a.manager.DownloadDir(),
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(dir), nil
}

// SetDownloadDir: 设置下载目录 (空 = 用系统默认)。
func (a *App) SetDownloadDir(dir string) error { return a.manager.SetDownloadDir(dir) }

// Settings: 客户端设置。
func (a *App) Settings() engine.SettingsView { return a.manager.Settings() }

// SetMaxConcurrent: 同时下载的任务数上限 (0 = 不限)。
func (a *App) SetMaxConcurrent(n int) error { return a.manager.SetMaxConcurrent(n) }

// SetChunkMB: 分段大小 (MB, 只影响新建任务)。
func (a *App) SetChunkMB(n int) error { return a.manager.SetChunkMB(n) }

// SetPinEntry: 锁定入口节点 (拒跟 302 到其它节点, 只影响新建任务)。
func (a *App) SetPinEntry(on bool) error { return a.manager.SetPinEntry(on) }

// SpeedTestAll: 并发实测集群各节点从当前网络的下载吞吐。
func (a *App) SpeedTestAll() []engine.NodeSpeedView {
	v, err := a.manager.SpeedTestAll()
	if err != nil {
		return []engine.NodeSpeedView{{Name: "测速失败", MBps: -1, Err: err.Error()}}
	}
	return v
}

// RememberedURL: 上次用过的服务器地址 (登录页预填; 不是凭据)。
func (a *App) RememberedURL() string { return a.manager.RememberedURL() }
