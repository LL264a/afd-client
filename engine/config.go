package engine

// config.go — 客户端持久化配置。
//
// 配置落盘在 %USERPROFILE%\.afd-client.json (0600), 含会话 cookie ——
// 等同于"已登录", 泄露即等于泄露面板账号。写入一律 0600。

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// Server: 已登录的 AFD 服务器 (会话)。
type Server struct {
	URL    string `json:"url"`    // 面板 base, 如 https://afd.ll264a.xin
	User   string `json:"user"`   // 登录账号
	Cookie string `json:"cookie"` // afd_session=<value> (7 天)
	Token  string `json:"token"`  // 24h 派生 Bearer (兜底)
}

// Config: 客户端持久化配置。
type Config struct {
	Servers []Server `json:"servers,omitempty"` // 已登录的服务器
	// RememberedURL 只是"记住上次用的服务器地址", 供登录页预填。
	// **不构成凭据**: 旧配置里的 auth_token 不再自动当会话用 ——
	// 客户端未做任何登录动作就不该显示集群信息 (v0.4.0)。
	RememberedURL string `json:"remembered_url,omitempty"`
	// DownloadDir: 默认下载目录 (空 = 用 DefaultDownloadDir)。
	// v0.6.0 起真正生效 —— 之前前端一直传空串, 引擎回落到进程 CWD,
	// 文件全落在程序启动目录而不是用户选的地方。
	DownloadDir string `json:"download_dir,omitempty"`
	// MaxConcurrent: 同时下载的任务数上限 (0 = 不限)。
	MaxConcurrent int `json:"max_concurrent,omitempty"`
	// ChunkMB: 分段大小 (MB, 0 = 默认 8)。只影响**新建**的任务 ——
	// 恢复的任务按状态文件里已记录的分段边界继续。
	ChunkMB int `json:"chunk_mb,omitempty"`
	// PinEntry: 锁定入口节点 —— 拒绝跟随面板 302 到集群其它节点。
	// 入口 (通常最近/最快) 直连供流; 某入口远快于跨域节点时开启
	// (如 SZ 满速 25MB/s 而 HK 跨境 0.4MB/s, 轮询反而拖慢一半)。
	// 只影响**新建**的任务。
	PinEntry bool `json:"pin_entry,omitempty"`
	// SpeedLimitMBps: 全局下载速度上限 (MB/s, 0 = 不限)。
	SpeedLimitMBps int `json:"speed_limit_mbps,omitempty"`
	// AutoRetryMax v0.23.0: 任务级失败自动重试次数上限 (0 = 关; 默认 3)。
	AutoRetryMax int `json:"auto_retry_max,omitempty"`
	// Queues v0.23.0: 下载队列 (main 内置, MaxConcurrent=0 不限)。
	Queues []QueueConf `json:"queues,omitempty"`
	// QueueSchedules v0.37.0: 队列级周期调度 (每队列一条, Name 对应
	// conf.Queues 或内置 main; 启用规则到点自动恢复/暂停整队列, 支持跨
	// 午夜, 见 queue_schedule.go)。空 = 无调度 (全部手动管理)。
	QueueSchedules []QueueSchedule `json:"queue_schedules,omitempty"`
	// SiteAuths v0.23.0: 站点认证库 (按 host 记请求头, 新任务自动带)。
	SiteAuths []SiteAuth `json:"site_auths,omitempty"`
	// AutoCategory v0.23.0: 按扩展名自动归档到下载根子目录 (默认目录时生效)。
	AutoCategory bool `json:"auto_category,omitempty"`
	// ProxyURL v0.23.0: 下载/面板代理 (空=系统环境变量; direct=直连;
	// http(s)://host:port 或 socks5://host:port)。保存后重启生效。
	ProxyURL string `json:"proxy_url,omitempty"`
	// SpeedSchedule v0.18.0: 计划限速规则文本 (每行 "HH:MM-HH:MM MB/s",
	// 支持跨午夜; 配置后完全接管全局限速, 无命中 = 不限)。空 = 无计划。
	SpeedSchedule string `json:"speed_schedule,omitempty"`
	// CloseAction: 点窗口右上角 × 的行为: ""(=ask 首次询问) | tray 缩到托盘 | exit 直接退出。
	CloseAction string `json:"close_action,omitempty"`
	// ClipboardMonitor: 监视剪贴板中的下载链接。
	ClipboardMonitor bool `json:"clipboard_monitor,omitempty"`
	// AfterDone: 全部任务完成后的动作: ""(无) | exit 退出客户端 | shutdown 关机。
	AfterDone string `json:"after_done,omitempty"`
	// SkipConfirm: 跳过下载前确认对话框 (默认 false = 先探测确认, IDM 惯例)。
	SkipConfirm bool `json:"skip_confirm,omitempty"`
	// ConflictPolicy: 重名文件策略: ""(=auto-rename) | overwrite | ask。
	ConflictPolicy string `json:"conflict_policy,omitempty"`
	// Theme: 应用主题: ""(=default 默认暗色) | light 白色 | black 纯黑 | custom 自定义。
	Theme string `json:"theme,omitempty"`
	// ThemeRGB: custom 主题的背景色 "R,G,B" (各 0-255)。
	ThemeRGB string `json:"theme_rgb,omitempty"`
	// BGImage: 背景图片绝对路径 (空 = 无壁纸)。
	BGImage string `json:"bg_image,omitempty"`
	// BGDim: 背景图暗化百分比 0-90 (0 = 不暗化)。
	BGDim int `json:"bg_dim,omitempty"`
	// LibInlineButtons v0.26.0: 文件库行内按钮显示策略:
	// ""(=all 显示全部行内按钮) | "none" 只留勾选框 (操作走右键/双击)。
	LibInlineButtons string `json:"lib_inline_buttons,omitempty"`
	// DblClickAction v0.26.0: 文件库行双击动作:
	// ""(=open 打开文件) | "folder" 打开所在文件夹 | "none" 无动作。
	DblClickAction string `json:"dblclick_action,omitempty"`

	mu sync.Mutex // 串行化落盘 (见 save)
	// engineMu v0.34.0: Manager.m.mu 的指针 (NewManager 注入) —— save 的
	// 序列化必须在字段写入的同一把锁下, 否则与并发 setter 构成 data race
	// (slice 头撕裂可 panic)。独立 Config (LoadConfig 迁移路径) 为 nil,
	// 退化为仅 mu 串行。
	engineMu *sync.Mutex
}

// ConfigPath: 配置文件路径 (%USERPROFILE%\.afd-client.json)。
func ConfigPath() string {
	if p := os.Getenv("AFD_CLIENT_CONFIG"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".afd-client.json"
	}
	return filepath.Join(home, ".afd-client.json")
}

// LoadConfig 读配置。
//
// v0.4.0: 旧格式 {nodes:[{url,token}]} **不再迁移成已登录会话** ——
// 只记住服务器地址 (RememberedURL, 登录页预填), token 丢弃。旧版静默
// 迁移导致"打开客户端就显示集群节点", 与"不登录 = 普通下载器"的原则冲突。
func LoadConfig() (*Config, error) {
	p := ConfigPath()
	b, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return &Config{}, nil
		}
		return nil, err
	}
	// 容错: 用户拿记事本手工改配置, 存出来常带 UTF-8 BOM —— json 会整体
	// 解析失败, 所有设置静默丢失。剥掉 BOM 再解。
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	// 旧格式 (顶层 "nodes" 数组): 只取地址, 不取 token —— 必须先于新格式判断,
	// 否则旧文件也能解进 Config (字段全零) 而丢掉迁移。
	var legacy struct {
		Nodes []struct {
			URL   string `json:"url"`
			Token string `json:"token"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(b, &legacy); err == nil && len(legacy.Nodes) > 0 {
		c := &Config{RememberedURL: strings.TrimRight(legacy.Nodes[0].URL, "/")}
		// 落盘一次, 避免每次启动重复迁移 (旧 token 就此丢弃)
		_ = c.save()
		return c, nil
	}
	// 新格式: 能解就收。不再逐字段判"是否值得收" —— 每加一个设置字段都得
	// 记得改那个判断, 已经为它修过两次 (v0.10.0 BOM/主题两坑)。
	var c Config
	if err := json.Unmarshal(b, &c); err == nil {
		return &c, nil
	}
	// 解析失败 → 试一次容错修复: 手写配置里 Windows 路径常写成单反斜杠
	// (E:\Download\wall.png —— "\W" 是非法 JSON 转义, 整份配置会被判死,
	// 全部设置静默回默认)。把非法的 "\X" 修正为 "\\X" 再试。
	if json.Unmarshal(repairInvalidEscapes(b), &c) == nil {
		return &c, nil
	}
	return &Config{}, nil
}

// repairInvalidEscapes: 字符串外把非法的 "\X" (X 不属于合法转义字符)
// 修正为 "\\X"; 合法转义 (\" \\ \/ \b \f \n \r \t \uXXXX) 原样保留。
func repairInvalidEscapes(b []byte) []byte {
	out := make([]byte, 0, len(b)+16)
	inStr := false
	for i := 0; i < len(b); i++ {
		ch := b[i]
		if !inStr {
			if ch == '"' {
				inStr = true
			}
			out = append(out, ch)
			continue
		}
		if ch == '\\' && i+1 < len(b) {
			n := b[i+1]
			switch n {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				out = append(out, ch, n) // 合法转义
				i++
				continue
			case 'u':
				out = append(out, ch, n) // \uXXXX 信任为合法
				i++
				continue
			}
			out = append(out, ch, ch) // 非法转义 → 双写成 "\\X"
			continue
		}
		if ch == '"' {
			inStr = false
		}
		out = append(out, ch)
	}
	return out
}

func (c *Config) save() error {
	// 配置可能被登录 / 断开 / 改设置并发写 —— 串行化 + 原子改名,
	// 半截的配置 = 会话丢失 = 用户被登出。
	// v0.30.2: 序列化挪进锁内 —— 旧代码锁外取快照, 两个 setter 并发时
	// 后落盘的会覆盖先落盘的 (丢更新)。
	// v0.34.0: 序列化再挪进 engineMu (Manager.m.mu, 字段写入的同一把锁)
	// —— 旧版 marshal 只持 c.mu, 与并发 setter 的字段写入 (m.mu 下) 仍构成
	// data race (Servers/Queues slice 头撕裂可 panic)。所有调用方都在释放
	// m.mu 之后才调 save() (已逐点核验), 无自死锁; 独立 Config (LoadConfig
	// 迁移路径) engineMu 为 nil, 退化为仅 mu 串行。
	if c.engineMu != nil {
		c.engineMu.Lock()
		defer c.engineMu.Unlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	b, _ := json.MarshalIndent(c, "", "  ")
	return writeFileAtomic(ConfigPath(), b)
}

// currentServer: 第一台已登录的服务器 (有会话 cookie 的第一台)。
func (c *Config) currentServer() Server {
	for _, s := range c.Servers {
		if s.Cookie != "" || s.Token != "" {
			return s
		}
	}
	return Server{}
}

// DefaultDownloadDir: 默认下载目录。
//
// Windows: 有 E: 盘用 E:\Download, 否则用户目录下的 Downloads;
// 其他平台: ~/Downloads。
// 测试钩子: AFD_CLIENT_TEST_DLDIR 环境变量优先 (useTempDownloadDir)。
func DefaultDownloadDir() string {
	if p := os.Getenv("AFD_CLIENT_TEST_DLDIR"); p != "" {
		return p
	}
	if runtime.GOOS == "windows" {
		if _, err := os.Stat("E:\\"); err == nil {
			return `E:\Download`
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return filepath.Join(home, "Downloads")
}

// QueueConf v0.23.0: 一个下载队列 (调度面板管理; main 内置不可删)。
type QueueConf struct {
	Name          string `json:"name"`
	MaxConcurrent int    `json:"max_concurrent,omitempty"` // 0 = 不限
}

// SiteAuth v0.23.0: 一个站点的认证请求头 (host 匹配, 新任务自动带)。
type SiteAuth struct {
	Host    string            `json:"host"`
	Headers map[string]string `json:"headers"`
}

// QueueSchedule v0.37.0: 队列级周期调度 (IDM Scheduler 的队列语义) ——
// 到启动时刻自动恢复该队列的任务, 到停止时刻自动暂停。Start/Stop 为
// "HH:MM" (本地时区); Stop < Start = 跨午夜 (22:00-06:00 = 22 点到次日
// 6 点); Start == Stop 视为无效 (想要全天用 00:00-23:59)。
// Enabled=false 的规则仅存档, 巡回跳过。Name 对应既有队列 (main 也允许)。
type QueueSchedule struct {
	Name    string `json:"name"`
	Start   string `json:"start,omitempty"`
	Stop    string `json:"stop,omitempty"`
	Enabled bool   `json:"enabled"`
}
