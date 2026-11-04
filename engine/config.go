package engine

// config.go — 客户端持久化配置。
//
// 配置落盘在 %USERPROFILE%\.afd-client.json (0600), 含会话 cookie ——
// 等同于"已登录", 泄露即等于泄露面板账号。写入一律 0600。

import (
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

	mu sync.Mutex // 串行化落盘 (见 save)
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
	var c Config
	if err := json.Unmarshal(b, &c); err == nil && (len(c.Servers) > 0 || c.RememberedURL != "" ||
		c.DownloadDir != "" || c.MaxConcurrent != 0 || c.ChunkMB != 0) {
		return &c, nil
	}
	// 旧格式: 只取地址, 不取 token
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
	return &Config{}, nil
}

func (c *Config) save() error {
	b, _ := json.MarshalIndent(c, "", "  ")
	// 配置可能被登录 / 断开 / 改设置并发写 —— 串行化 + 原子改名,
	// 半截的配置 = 会话丢失 = 用户被登出。
	c.mu.Lock()
	defer c.mu.Unlock()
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
func DefaultDownloadDir() string {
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
