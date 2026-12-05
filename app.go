package main

// app.go — Wails 绑定层: 前端 (WebView2) 通过 window.go.main.App.* 调用。
//
// 模式门控:
//   empty   未添加服务器 — 普通下载器 (游客), 集群接口全部拒绝
//   cluster 已登录 — 解锁文件库 / 多源下载 / 节点显示

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"git.ll264a.cn/ll264/afd-client/engine"
)

const appVersion = "v0.37.11"

// App: 前端可调用的方法集。
type App struct {
	ctx           context.Context
	manager       *engine.Manager
	quitConfirmed atomic.Bool // 用户已明确选择退出 → OnBeforeClose 放行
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

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	appCtx = ctx
	watchSecondInstance(a, ctx)
	startClipboardWatcher(a, func(urls []string) { handleClipboardURLs(a, urls) })
	// v0.36.4: afd:// URL 协议注册 (HKCU\Software\Classes\afd, 每次启动幂等
	// 重写, exe 换路径自愈; 与安装包 [Registry] / 手动 .reg 同键互覆盖)。
	// goroutine 跑 + 失败静默: 注册挂了只丢协议唤起功能, 不影响启动。
	go registerAfdProtocol()
	// v0.36.3: 命令行请求下发 —— 首实例带 /d 启动时, 等前端就绪
	// (frontend:ready) 再发 "cli:add", 免事件时序问题。第二实例经 IPC
	// 到达的请求由 watchSecondInstance 实时 emit, 不走这里。
	wailsruntime.EventsOn(ctx, "frontend:ready", func(...interface{}) {
		cliMarkReady(func(req CLIRequest) {
			wailsruntime.EventsEmit(ctx, "cli:add", req)
		})
	})
	// 「下载完成后动作」: exit=退出客户端, shutdown=关机 (60s 缓冲, 可 shutdown /a 撤销)
	a.manager.SetOnAllDone(func(action string) {
		switch action {
		case "exit":
			if a.ctx != nil {
				a.quitConfirmed.Store(true)
				wailsruntime.Quit(a.ctx)
			}
		case "shutdown":
			// v0.35.5: 先起命令再通知 —— 旧版先 emit "60 秒后关机" 再 Start,
			// Start 失败 (被安全软件拦截/命令缺失) 用户拿着不存在的倒计时干等。
			cmd := exec.Command("shutdown", "/s", "/t", "60")
			if err := cmd.Start(); err == nil {
				wailsEventsEmit("all-done:shutdown")
			} else {
				wailsEventsEmitData("all-done:shutdown", map[string]any{"ok": false, "err": err.Error()})
			}
		}
	})
}

// beforeClose: 点窗口 × 的总闸 —— 关窗 ≠ 退出 (托盘方案核心)。
//
//   - ask (默认): 拦下关闭, 让前端弹「放到托盘 / 关闭并结束」询问框
//   - tray: 直接藏窗口, 下载继续
//   - exit: 放行退出 (托盘托盘图标随后由 stopTray 收掉)
//
// quitConfirmed: 托盘「退出」/ 关机动作已明确请求过退出, 不再拦。
func (a *App) beforeClose(ctx context.Context) bool {
	if a.quitConfirmed.Load() {
		return false
	}
	switch a.manager.CloseAction() {
	case "tray":
		wailsruntime.WindowHide(ctx)
		return true
	case "exit":
		return false
	default:
		// 带上正在下载/排队的任务数 —— 前端询问框据此显示"中断"警告条
		wailsEventsEmitData("close-requested", map[string]int{"active": a.manager.ActiveCount()})
		return true
	}
}

// ResolveClose: 关闭询问框的用户选择 (action: tray|exit; remember=不再询问)。
func (a *App) ResolveClose(action string, remember bool) {
	if remember {
		_ = a.manager.SetCloseAction(action)
	}
	if action == "tray" {
		if a.ctx != nil {
			wailsruntime.WindowHide(a.ctx)
		}
		return
	}
	a.quitConfirmed.Store(true)
	if a.ctx != nil {
		wailsruntime.Quit(a.ctx)
	}
}

// Version: 客户端版本号。
func (a *App) Version() string { return appVersion }

// Session: 当前会话状态 (mode: empty=未添加服务器, cluster=已登录)。
func (a *App) Session() engine.SessionView { return a.manager.Session() }

// Unauthorized: 会话是否已过期。
func (a *App) Unauthorized() bool { return a.manager.Unauthorized() }

// Login: 登录面板 (账号密码) → 解锁集群功能。
// v0.35.5: session:login/logout 死事件已删 —— 前端直接消费 Login/Logout
// 的返回值刷新界面, 事件从未被监听 (session:expired 保留, 有即时性价值)。
func (a *App) Login(base, user, pass string) (engine.SessionView, error) {
	return a.manager.Login(base, user, pass)
}

// Logout: 登出 → 回普通下载器。
func (a *App) Logout() { a.manager.Logout() }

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

// StartMagnet v0.38.0: BT/磁力任务 (magnet:?xt=urn:btih:/btmh:, v1/v2 都
// 接受; 单文件种子落 outDir/name, 多文件种子明确报错)。conns 仅作展示。
func (a *App) StartMagnet(magnetURI, name, outDir string, conns int) (string, error) {
	return a.manager.StartMagnet(magnetURI, name, outDir, conns)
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

// TaskDetail v0.35.0: 详情页重数据 (日志时间线/分段表) 按需拉取 ——
// States 轮询不再承载这两块 (见 engine.TaskDetailView)。
func (a *App) TaskDetail(id string) engine.TaskDetailView { return a.manager.TaskDetail(id) }

// PauseTask: 暂停任务。
func (a *App) PauseTask(id string) { a.manager.Pause(id) }

// ResumeTask: 继续任务 (error 态清错重启)。
func (a *App) ResumeTask(id string) { a.manager.Resume(id) }

// RemoveTask: 移除任务。deleteFile=true 连同磁盘文件一起删 (IDM"取消任务"
// 语义: 未完成的下载 = 提前做的缓存, 取消即清; done 任务传 false 保文件)。
// 返回错误 = 文件删除失败 (可能被占用), 前端提示。
func (a *App) RemoveTask(id string, deleteFile bool) error {
	return a.manager.RemoveEx(id, deleteFile)
}

// PauseAllTasks / ResumeAllTasks: 托盘同款的全局暂停/继续 (前端工具栏用)。
func (a *App) PauseAllTasks()  { a.manager.PauseAll() }
func (a *App) ResumeAllTasks() { a.manager.ResumeAll() }

// MoveTask: 调整任务在列表/队列中的位置 (-1 上移 / +1 下移, 只影响排队中的)。
func (a *App) MoveTask(id string, dir int) { a.manager.MoveTask(id, dir) }

// StartURLBatch: 批量导入 —— 每条链接各建一个任务 (区别于多源合并)。
func (a *App) StartURLBatch(urls []string, outDir string, conns int) []engine.BatchResult {
	return a.manager.StartURLBatch(urls, outDir, conns)
}

// ActiveTaskForURL v0.27.0: 该链接是否已有进行中任务 (剪贴板去重/确认框警示)。
func (a *App) ActiveTaskForURL(url string) engine.TaskActiveView {
	return a.manager.ActiveTaskByURL(url)
}

// ClusterNodes: 集群节点列表 (富状态: 在线/磁盘/延迟/负载, 仅登录态)。
func (a *App) ClusterNodes() ([]engine.NodeView, error) { return a.manager.ClusterNodes() }

// ClusterStatus: 集群统计 (在线数/磁盘/版本/降级, 仅登录态)。
func (a *App) ClusterStatus() (engine.ClusterStatusView, error) { return a.manager.ClusterStatus() }

// ServerCards: 服务器卡片 (头像/用户名/版本, 逐台已登录服务器; 30s 缓存)。
func (a *App) ServerCards() []engine.ServerCardView { return a.manager.ServerCards() }

// ServerCardsRefresh: 强制重探服务器卡片 (绕过缓存; 集群页手动刷新/登录后取新)。
func (a *App) ServerCardsRefresh() []engine.ServerCardView { return a.manager.ServerCardsRefresh() }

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

// SetSpeedLimitMBps: 全局下载速度上限 (0 = 不限, 立即生效)。
func (a *App) SetSpeedLimitMBps(n int) error { return a.manager.SetSpeedLimitMBps(n) }

// SetSpeedSchedule v0.18.0: 计划限速规则文本 (每行 "HH:MM-HH:MM MB/s")。
// v0.31.0: 返回可解析规则数 (0 = 全部坏行, 前端提示而非假成功)。
func (a *App) SetSpeedSchedule(text string) (int, error) {
	n, err := a.manager.SetSpeedSchedule(text)
	return n, err
}

// SetTaskNodeBlocked v0.19.0: 任务级禁用/启用供流节点。
func (a *App) SetTaskNodeBlocked(id, host string, blocked bool) error {
	return a.manager.SetTaskNodeBlocked(id, host, blocked)
}

// CancelTaskSchedule v0.22.0: 取消任务定时 (调度面板用)。
func (a *App) CancelTaskSchedule(id string) error { return a.manager.CancelTaskSchedule(id) }

// History v0.20.0: 下载历史 (新的在前)。
func (a *App) History() []engine.HistoryEntry { return a.manager.History() }

// ClearHistory v0.20.0: 清空下载历史。
func (a *App) ClearHistory() { a.manager.ClearHistory() }

// RemoveHistoryItem v0.20.0: 删除单条历史。
func (a *App) RemoveHistoryItem(id string) { a.manager.RemoveHistory(id) }

// SetCloseAction: 点窗口 × 的行为 ("ask" 询问 | "tray" 缩托盘 | "exit" 退出)。
func (a *App) SetCloseAction(s string) error { return a.manager.SetCloseAction(s) }

// SetClipboardMonitor: 剪贴板监视开关。
func (a *App) SetClipboardMonitor(on bool) error { return a.manager.SetClipboardMonitor(on) }

// SetAfterDone: 下载完成后动作 ("" 无 | "exit" 退出客户端 | "shutdown" 关机)。
func (a *App) SetAfterDone(s string) error { return a.manager.SetAfterDone(s) }

// ConfirmDownload / SetConfirmDownload: 下载前先探测确认 (默认开)。
func (a *App) ConfirmDownload() bool { return a.manager.ConfirmDownload() }

func (a *App) SetConfirmDownload(on bool) error { return a.manager.SetConfirmDownload(on) }

// ConflictPolicy / SetConflictPolicy: 重名文件策略 (auto-rename | overwrite | ask)。
func (a *App) ConflictPolicy() string { return a.manager.ConflictPolicy() }

func (a *App) SetConflictPolicy(s string) error { return a.manager.SetConflictPolicy(s) }

// SetLibInlineButtons v0.26.0: 文件库行内按钮显示策略 ("all" 显示 | "none" 只留勾选框)。
func (a *App) SetLibInlineButtons(s string) error { return a.manager.SetLibInlineButtons(s) }

// SetDblClickAction v0.26.0: 文件库行双击动作 ("open" | "folder" | "none")。
func (a *App) SetDblClickAction(s string) error { return a.manager.SetDblClickAction(s) }

// ProbeURL: 下载前确认框的探测 (文件名/大小/分段能力/磁盘剩余, 不下载)。
func (a *App) ProbeURL(rawURL string) (engine.URLProbeView, error) { return a.manager.ProbeURL(rawURL) }

// StartURLAs: 带显式文件名与冲突策略的单源下载 (确认框 "开始下载" 用)。
func (a *App) StartURLAs(rawURL, name, outDir string, conns int, policy string) (string, error) {
	return a.manager.StartURLAs(rawURL, name, outDir, conns, policy)
}

// OpenPath: 用系统默认程序打开文件 (区别于 OpenDir 的打开目录)。
// v0.30.3: Windows 改走 rundll32 FileProtocolHandler —— 旧 `cmd /c start`
// 对文件名里的 & (合法字符, sanitize 不滤) 会被 cmd 当命令分隔符 = 命令注入。
func (a *App) OpenPath(path string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", path)
	case "darwin":
		cmd = exec.Command("open", path)
	default:
		cmd = exec.Command("xdg-open", path)
	}
	return cmd.Start()
}

// DeleteLocalFile: 删除本地文件 (路径必须在下载目录内)。
func (a *App) DeleteLocalFile(path string) error { return a.manager.DeleteLocalFile(path) }

// RenameLocalFile: 重命名本地文件 (文件库右键「重命名」; 断点状态跟着走)。
func (a *App) RenameLocalFile(path, newName string) error {
	return a.manager.RenameLocalFile(path, newName)
}

// RebuildDownload: 由历史记录的源地址重建一个多源下载任务 (文件库右键「重新下载」)。
//
// 历史里存的是"去凭证"的源地址, 直接拿去下 AFD 源会 401 —— 凭据由引擎在
// 这里按地址匹配已登录服务器补回 (前端永远不碰 cookie)。
// 目标目录 = 原文件所在目录, 重名由 auto-rename 策略自动让开 (x (1).ext)。
func (a *App) RebuildDownload(name string, urls []string, outDir string, conns int) (string, error) {
	sources := a.manager.SourcesFromURLs(urls)
	if len(sources) == 0 {
		return "", errors.New("没有可用的下载地址")
	}
	return a.manager.StartMultiTask(name, sources, outDir, conns)
}

// OpenWith: 用系统「打开方式」对话框选程序打开文件 (Windows OpenWith)。
//
// 无公开 Win32 API 能直接开这个对话框 —— 走 shell32 的 OpenAs_RunDLL。
// 非 Windows 平台不支持, 前端据此隐藏菜单项。
func (a *App) OpenWith(path string) error {
	if runtime.GOOS != "windows" {
		return errors.New("当前系统不支持「打开方式」")
	}
	return exec.Command("rundll32.exe", "shell32.dll,OpenAs_RunDLL", path).Start()
}

// DeleteServerFile: 删除服务器上的文件 (逐台已登录服务器 best-effort)。
func (a *App) DeleteServerFile(path string) error { return a.manager.DeleteServerFile(path) }

// SetTheme: 应用主题 ("default" | "light" | "black" | "custom")。
func (a *App) SetTheme(mode string) error { return a.manager.SetTheme(mode) }

// SetThemeRGB: custom 主题背景色 ("R,G,B")。
func (a *App) SetThemeRGB(rgb string) error { return a.manager.SetThemeRGB(rgb) }

// PickBGImage: 弹原生图片选择框, 选中即设为壁纸 (返回路径; 取消返回空)。
func (a *App) PickBGImage() (string, error) {
	if a.ctx == nil {
		return "", nil
	}
	path, err := wailsruntime.OpenFileDialog(a.ctx, wailsruntime.OpenDialogOptions{
		Title: "选择背景图片",
		Filters: []wailsruntime.FileFilter{
			{DisplayName: "图片 (png/jpg/webp/gif/bmp)", Pattern: "*.png;*.jpg;*.jpeg;*.webp;*.gif;*.bmp"},
		},
	})
	if err != nil {
		return "", err
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return "", nil // 用户取消
	}
	if err := a.manager.SetBGImage(path); err != nil {
		return "", err
	}
	return path, nil
}

// ClearBGImage: 清除壁纸。
func (a *App) ClearBGImage() error { return a.manager.SetBGImage("") }

// SetBGDim: 壁纸暗化百分比 (0-90)。
func (a *App) SetBGDim(n int) error { return a.manager.SetBGDim(n) }

// BGImageData: 壁纸内容 → data URL (WebView2 禁止页面直接读 file://,
// 由后端代读后转 base64 内联给前端)。无壁纸/文件读不到返回空串。
func (a *App) BGImageData() (string, error) {
	path := a.manager.BGImage()
	if path == "" {
		return "", nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", nil // 图片可能已被移动/删除: 当作无壁纸, 不打断启动
	}
	if len(b) > 20<<20 {
		return "", errors.New("背景图片超过 20MB, 请换一张小一些的")
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "data:image/png;base64," + base64.StdEncoding.EncodeToString(b), nil
	case ".jpg", ".jpeg":
		return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(b), nil
	case ".webp":
		return "data:image/webp;base64," + base64.StdEncoding.EncodeToString(b), nil
	case ".gif":
		return "data:image/gif;base64," + base64.StdEncoding.EncodeToString(b), nil
	case ".bmp":
		return "data:image/bmp;base64," + base64.StdEncoding.EncodeToString(b), nil
	}
	return "", errors.New("不支持的图片格式")
}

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

// StartURLAsAdvanced v0.20.0: 直链任务完整形态 (站点认证请求头 + 定时开始)。
func (a *App) StartURLAsAdvanced(rawURL, name, outDir string, conns int, policy, headersText, startAtLocal string) (string, error) {
	return a.manager.StartURLAsAdvanced(rawURL, name, outDir, conns, policy, headersText, startAtLocal)
}

// ---- v0.23.0 暴露 ----

// SetAutoRetryMax: 自动重试次数上限 (0 = 关)。
func (a *App) SetAutoRetryMax(n int) error { return a.manager.SetAutoRetryMax(n) }

// Queues: 队列列表 (调度面板)。
func (a *App) Queues() []engine.QueueConf { return a.manager.Queues() }

// AddQueue / RemoveQueue / SetQueueLimit: 队列管理 (调度面板)。
func (a *App) AddQueue(name string, n int) error   { return a.manager.AddQueue(name, n) }
func (a *App) RemoveQueue(name string) error       { return a.manager.RemoveQueue(name) }
func (a *App) SetTaskQueue(id, queue string) error { return a.manager.SetTaskQueue(id, queue) }

// SetQueueLimit v0.30.3: 改队列并发上限 (调度面板) —— v0.23.0 起前端就在
// 调用, 但绑定一直没暴露 (App.SetQueueLimit is not a function, 功能整体失效)。
func (a *App) SetQueueLimit(name string, n int) error { return a.manager.SetQueueLimit(name, n) }

// QueueSchedules / SetQueueSchedule / RemoveQueueSchedule v0.37.0: 队列级
// 周期调度 (调度面板) —— 每队列一条启停时刻规则, 到点自动恢复/暂停整队列
// (支持跨午夜, 见 engine.QueueSchedule / queue_schedule.go)。
func (a *App) QueueSchedules() []engine.QueueSchedule { return a.manager.QueueSchedules() }
func (a *App) SetQueueSchedule(rule engine.QueueSchedule) error {
	return a.manager.SetQueueSchedule(rule)
}
func (a *App) RemoveQueueSchedule(name string) error { return a.manager.RemoveQueueSchedule(name) }

// SiteAuths / SetSiteAuth / RemoveSiteAuth: 站点认证库 (设置页)。
func (a *App) SiteAuths() []engine.SiteAuth           { return a.manager.SiteAuths() }
func (a *App) SetSiteAuth(host, headers string) error { return a.manager.SetSiteAuth(host, headers) }
func (a *App) RemoveSiteAuth(host string) error       { return a.manager.RemoveSiteAuth(host) }

// SetAutoCategory / SetProxyURL / ProxyURL: 分类与代理 (设置页)。
func (a *App) SetAutoCategory(on bool) error { return a.manager.SetAutoCategory(on) }
func (a *App) SetProxyURL(u string) error    { return a.manager.SetProxyURL(u) }
func (a *App) ProxyURL() string              { return a.manager.ProxyURL() }

// ExportTasksDialog / ImportTasksDialog: 任务清单导入导出 (文件对话框)。
func (a *App) ExportTasksDialog() (string, error) {
	path, err := wailsruntime.SaveFileDialog(a.ctx, wailsruntime.SaveDialogOptions{
		DefaultFilename: "afd-tasks-export.json",
		Filters:         []wailsruntime.FileFilter{{DisplayName: "AFD 任务清单 (*.json)", Pattern: "*.json"}},
	})
	if err != nil || path == "" {
		return "", err
	}
	if err := a.manager.ExportTasksTo(path); err != nil {
		return "", err
	}
	return path, nil
}

// ImportTasksDialog: 打开文件对话框导入任务清单。
//
// v0.37.7: 用户取消对话框时返回 (-1, nil) —— 原来返回 0, 前端把 0 一律显示成
// 「没有新任务 (全部已存在或条目无效)」, 用户以为自己的清单有问题, 反复导入换文件试。
func (a *App) ImportTasksDialog() (int, error) {
	path, err := wailsruntime.OpenFileDialog(a.ctx, wailsruntime.OpenDialogOptions{
		Filters: []wailsruntime.FileFilter{{DisplayName: "AFD 任务清单 (*.json)", Pattern: "*.json"}},
	})
	if err != nil {
		return 0, err
	}
	if path == "" {
		return -1, nil // 用户取消了 —— 不是错误, 也不是"没有新任务"
	}
	return a.manager.ImportTasksFrom(path)
}

func init() { engine.CurrentVersion = func() string { return appVersion } }

// ---- v0.24.0 暴露 ----

// StartHLS: m3u8 任务 (新建对话框识别 .m3u8 自动走)。
func (a *App) StartHLS(rawURL, name, outDir string, conns int, policy string) (string, error) {
	return a.manager.StartHLS(rawURL, name, outDir, conns, policy)
}

// CheckUpdate: 检查 gitea 最新 release。
func (a *App) CheckUpdate() (*engine.UpdateInfo, error) { return engine.CheckUpdate() }

// DownloadUpdate: 下载新版 exe 并验签 (放在 exe 同目录, 等待自动安装)。
// 下载进度经 "update:progress" 事件上报 (25MB+ 不给进度用户只能干等)。
func (a *App) DownloadUpdate(assetURL string) (string, error) {
	return engine.DownloadUpdate(assetURL, func(downloaded, total int64) {
		wailsEventsEmitData("update:progress", map[string]any{
			"downloaded": downloaded,
			"total":      total,
		})
	})
}

// RestartWithUpdate v0.37.3: 退出客户端并自动装上已下载的新版。
//
// 流程: 启动替换器 (独立进程) → 退出本进程 → 替换器等本进程退出后把新版
// 换到原位并重新拉起。用户只需点一下, 不必手动改名文件。
func (a *App) RestartWithUpdate() error {
	pending := engine.PendingUpdatePath()
	if pending == "" {
		return fmt.Errorf("没有待安装的新版 (请先下载)")
	}
	// 启动替换器: 它会等本进程退出后完成替换
	installed, err := engine.StartUpdateInstaller()
	if err != nil {
		return err
	}
	if !installed {
		return fmt.Errorf("启动替换器失败")
	}
	// 本进程退出 → 替换器接手
	if a.ctx != nil {
		a.quitConfirmed.Store(true)
		// 给替换器一点时间拿到本进程 PID 并进入等待
		go func() {
			time.Sleep(300 * time.Millisecond)
			wailsruntime.Quit(a.ctx)
		}()
	}
	return nil
}

// ScrapePage v0.25.0: 站点抓取 (网页 → 链接列表)。
func (a *App) ScrapePage(pageURL string) ([]string, error) { return a.manager.ScrapePage(pageURL) }

// ZipPreview v0.25.0: zip 条目预览 (详情页)。
func (a *App) ZipPreview(path string) ([]engine.ZipEntry, error) { return a.manager.ZipPreview(path) }
