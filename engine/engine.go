// Package engine: AFD 客户端下载引擎。
//
// engine.go — 任务管理器与会话。
//
// 两种运行模式:
//
//	guest   未添加服务器 — 普通下载器: 粘贴任意 HTTP(S) 直链, 多线程
//	        分段下载, 界面/引擎零集群信息。
//	cluster 已登录某台 AFD 服务器 (面板账号密码 → web-auth 会话) —
//	        解锁该服务器的文件库与多源调度下载: 每段走服务器 302 调度,
//	        由服务器把连接分摊到它的集群节点; 客户端只跟随重定向,
//	        不直接与集群其它节点通信。
//
// 会话: POST /api/web-auth/login (账号密码) → 7 天 afd_session cookie +
// 24h 派生 token; 全部面板请求携带 cookie(+token 兜底); 任一 401 →
// 会话过期, OnUnauthorized 回调通知 UI 弹回登录页。

package engine

import (
	"archive/zip"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// sessionCookie: 面板会话 cookie 名。
const sessionCookie = "afd_session"

// FileEntry 已移至 library.go。

// ChunkView: 分块状态 (分块网格; By = 供流来源)。
type ChunkView struct {
	Start int64  `json:"start"`
	End   int64  `json:"end"`
	Done  bool   `json:"done"`
	By    string `json:"by"`
}

// NodeStatView: 单来源供流统计。
type NodeStatView struct {
	Label   string `json:"label"`
	Host    string `json:"host,omitempty"` // 节点 host:port (v0.19.0 禁用按钮的数据源)
	Bytes   int64  `json:"bytes"`
	Segs    int64  `json:"segs"`
	Blocked bool   `json:"blocked,omitempty"` // 已被任务禁用 (详情页徽标)
}

// SourceHealthView: 单源健康度 —— 让 UI 看得见"这个源在拖后腿"。
type SourceHealthView struct {
	Label string  `json:"label"`
	Bytes int64   `json:"bytes"`
	Segs  int64   `json:"segs"`
	Fails int64   `json:"fails"`      // 连续失败次数
	Down  bool    `json:"down"`       // 已被停用 (连续失败超限)
	Speed float64 `json:"speed"` // 实测吞吐 EWMA (MB/s; 0 = 尚无样本)
}

// TaskView: 任务快照 (UI 数据源)。
type TaskView struct {
	ID         string             `json:"id"`
	Name       string             `json:"name"`
	Proto      string             `json:"proto"` // "多源下载" | "HTTP 直链"
	Source     string             `json:"source"`
	Path       string             `json:"path"`
	Created    string             `json:"created"`
	Status     string             `json:"status"` // down | paused | queued | done | error
	Error      string             `json:"error,omitempty"`
	Size       int64              `json:"size"`
	Done       int64              `json:"done"`
	Speed      float64            `json:"speed"`
	Conns      int                `json:"conns"`
	PerNode    []NodeStatView     `json:"per_node"`
	Sources    []string           `json:"sources,omitempty"` // 任务的源列表 (Label)
	Health     []SourceHealthView `json:"health,omitempty"`  // 各源健康度
	SHA256     string             `json:"sha256,omitempty"`      // 完成后的文件指纹 (后台计算)
	Hashing    bool               `json:"hashing,omitempty"`     // 指纹还在算
	Verify     string             `json:"verify,omitempty"`      // ok | mismatch (有预期指纹时才有)
	SourceURLs []string           `json:"source_urls,omitempty"` // 各源下载地址 (去凭证, 复制链接用)

	// IDM 式任务信息 (v0.13.1): 已用秒数 / 平均速度 MB/s / 排队位次 (1 起, 0=不在排队)
	ElapsedSec int64   `json:"elapsed_sec,omitempty"`
	AvgSpeed   float64 `json:"avg_speed,omitempty"`
	QueuePos   int     `json:"queue_pos,omitempty"`
	// RetryIn v0.17.0: 距下次自动重试的秒数 (error 态且已排程时 > 0; 0 = 无)
	RetryIn int64 `json:"retry_in,omitempty"`
	// StartAt v0.20.0: 定时开始时刻 (scheduled 态; 空 = 无)
	StartAt string `json:"start_at,omitempty"`
	// Queue v0.23.0: 所在队列 (main 省略)
	Queue string `json:"queue,omitempty"`
}

// TaskDetailView: 详情页专属重数据 (日志时间线/分段表) —— v0.35.0 从
// States 拆出: 600ms 轮询不再为每个任务拷全段表 + ≤200 行日志 (任务多时
// 纯属 GC 燃料), 详情页打开时按需拉取一次, 轮询期间跟随刷新。
type TaskDetailView struct {
	ID     string      `json:"id"`
	Logs   []string    `json:"logs"`
	Chunks []ChunkView `json:"chunks"`
}

// TaskDetail: 单任务的详情重数据 (id 不存在返回空壳)。
func (m *Manager) TaskDetail(id string) TaskDetailView {
	out := TaskDetailView{ID: id}
	t := m.task(id)
	if t == nil {
		return out
	}
	out.Logs = t.Logs()
	t.mu.Lock()
	out.Chunks = make([]ChunkView, len(t.chunks))
	for i, ch := range t.chunks {
		out.Chunks[i] = ChunkView{Start: ch.start, End: ch.end, Done: ch.done, By: ch.by}
	}
	t.mu.Unlock()
	return out
}

// SessionView: 会话状态 (UI 门控数据源)。
type SessionView struct {
	Mode    string       `json:"mode"` // empty | cluster
	Base    string       `json:"base,omitempty"`
	User    string       `json:"user,omitempty"`
	Error   string       `json:"error,omitempty"`
	Servers []ServerView `json:"servers,omitempty"` // 已连接的多台服务器
}

// ServerView: 一台已连接的 AFD 服务器 (展示用, 不含凭据)。
type ServerView struct {
	URL  string `json:"url"`
	User string `json:"user"`
}

// SettingsView: 客户端设置 (UI 设置页)。
type SettingsView struct {
	DownloadDir      string      `json:"download_dir"`
	MaxConcurrent    int         `json:"max_concurrent"` // 0 = 不限
	ChunkMB          int         `json:"chunk_mb"`
	PinEntry         bool        `json:"pin_entry"`         // 锁定入口节点 (拒跟 302 到其它节点)
	SpeedLimitMBps   int         `json:"speed_limit_mbps"`  // 全局速度上限 (0 = 不限)
	SpeedSchedule    string      `json:"speed_schedule"`    // 计划限速规则文本 (v0.18.0)
	SpeedNow         int         `json:"speed_now"`         // 当前生效限速 (计划接管时 = 规则值)
	CloseAction      string      `json:"close_action"`      // 点窗口 X: ""(=ask 询问) | tray | exit
	ClipboardMonitor bool        `json:"clipboard_monitor"` // 监视剪贴板链接
	AfterDone        string      `json:"after_done"`        // 全部完成后: ""(无) | exit | shutdown
	Theme            string      `json:"theme"`             // default | light | black | custom
	ThemeRGB         string      `json:"theme_rgb"`         // custom 背景色 "R,G,B"
	BGImage          string      `json:"bg_image"`          // 壁纸绝对路径 (空 = 无)
	BGDim            int         `json:"bg_dim"`            // 壁纸暗化 0-90
	ConfirmDownload  bool        `json:"confirm_download"`  // 下载前先探测确认 (默认开)
	ConflictPolicy   string      `json:"conflict_policy"`   // auto-rename | overwrite | ask
	AutoRetryMax     int         `json:"auto_retry_max"`    // 自动重试次数 (0=关, 默认3)
	AutoCategory     bool        `json:"auto_category"`     // 分类归档开关
	ProxyURL         string      `json:"proxy_url"`         // 代理 (空=环境变量/direct/URL)
	Queues           []QueueConf `json:"queues"`            // 队列列表
	SiteAuths        []SiteAuth  `json:"site_auths"`        // 站点认证库
	LibInlineButtons string      `json:"lib_inline_buttons"` // ""(=all) | "none" 文件库行内按钮
	DblClickAction   string      `json:"dblclick_action"`    // ""(=open) | "folder" | "none" 双击动作
}

// Manager: 管理会话与全部下载任务。
type Manager struct {
	conf         *Config
	cl           *Client
	mu           sync.Mutex
	tasks        map[string]*task
	order        []string
	counter      atomic.Int64
	manifestPath string
	// 下载历史 (v0.20.0): done 任务归档, 与 manifest 语义分离
	histMu           sync.Mutex
	hist             []HistoryEntry
	historyPath      string
	unauthorized     atomic.Bool
	onUnauthorizedFn func()

	// 并发调度: active = 正在跑的任务数, pending = 排队中的任务 id。
	// 两者的读写都在 m.mu 下; task.slotHeld 也由 m.mu 保护。
	active  int
	pending []string

	// manifestMu: 串行化任务清单的落盘 (见 saveManifest)。
	manifestMu sync.Mutex
	// manifestDebPending (atomic): saveManifestDebounced 单飞标志 —— 本实例
	// 已有防抖定时器在飞 (见 saveManifestDebounced)。
	manifestDebPending atomic.Bool
	// createMu: 串行化任务创建 (查重→冲突改名→注册的原子性, v0.31.0)。
	createMu sync.Mutex

	// 「下载完成后动作」(全部任务结束且无暂停任务时触发一次; 新任务启动时复位)
	onAllDoneFn    func(action string)
	afterDoneFired atomic.Bool
	// qActive v0.23.0: 各队列在跑任务数 (多队列并发; m.mu 保护)。
	qActive map[string]int
	// qsLastIn v0.37.0: 队列调度巡回记录的"上次窗口态" (per 规则 Name;
	// 与本次一致不动作 = 防巡回风暴, 见 queue_schedule.go)。
	qsLastIn map[string]bool
	// appliedLimit v0.18.0: 当前已生效的限速值 (MB/s) —— 计划限速巡回
	// 只在变化时换令牌桶 (重建桶重置余量 → 突发)。
	appliedLimit atomic.Int64

	// 节点显示名缓存 (见 nodeNamesFor): key = 服务器 URL, TTL 5 分钟。
	nodeNameMu    sync.Mutex
	nodeNameCache map[string]*nodeNamesEntry

	// 服务器卡片缓存 (见 ServerCards, v0.36.1): 每次探测 = 每台 2 个请求,
	// 文件库/设置页铺开身份展示后不再允许"调用即全量重探"。
	serverCardsCache atomic.Pointer[[]ServerCardView]
	serverCardsAt    atomic.Int64 // 最近一次探测的 UnixNano (0 = 失效)
	serverCardsMu    sync.Mutex   // single-flight: 并发调用只发一轮探测

	// 共享 BT 客户端 (v0.37.0, bt.go 管理; btMu 串行化懒创建)。
	// 包装类型避免 engine.go 直接依赖 anacrolix 包。
	btMu     sync.Mutex
	btClient *btClient
}

// nodeNamesEntry: 一台服务器的 "调度目标 host → 节点显示名" 快照。
type nodeNamesEntry struct {
	names map[string]string
	at    time.Time
}

// manifestEntry: 任务清单 (落盘, 供重启后恢复)。
//
// Sources 只存地址与标签, **不存 cookie/token** —— 恢复时按服务器地址
// 重新挂凭证 (凭证只活在配置与会话里)。
type manifestEntry struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	RelPath      string            `json:"rel_path,omitempty"`
	OutDir       string            `json:"out_dir"`
	Conns        int               `json:"conns"`
	Stream       bool              `json:"stream,omitempty"`
	ChunkSize    int64             `json:"chunk_size,omitempty"`
	Sources      []Source          `json:"sources,omitempty"`
	PerNode      []NodeStatView    `json:"per_node,omitempty"`      // 各源贡献持久化 (重启不归零)
	NameMap      map[string]string `json:"name_map,omitempty"`      // 调度目标 host → 节点显示名 (重启后标签不换名)
	BlockedHosts []string          `json:"blocked_hosts,omitempty"` // 任务级禁用节点 (v0.19.0)
	StartAt      time.Time         `json:"start_at,omitempty"`      // 定时开始 (v0.20.0)
	Queue        string            `json:"queue,omitempty"`         // 所在队列 (v0.23.0, main 省略)
	ExpectSHA    string            `json:"expect_sha,omitempty"`    // 预期指纹 (v0.25.4: 重启后继续比对 ✓/✗)
	// v0.30.0: done 任务跨重启保留在列表 (IDM 同款 —— 完成的任务不因重启消失)。
	// 断点状态文件完成时已清, 故 size/sha 单独记录; 恢复为全段 done 态, 不重下。
	Done bool   `json:"done,omitempty"`
	Size int64  `json:"size,omitempty"`
	SHA  string `json:"sha,omitempty"`
	// v0.34.0: HLS 任务标志 —— 段表的 start/end 存的是段索引而非字节偏移,
	// 段 URL 不落盘 (重启后重拉播放列表重建)。没有这个标志, 半成品 HLS 任务
	// 恢复成普通分段任务, 续传会把 m3u8 文本当文件写进 .ts 覆盖成品 (P1)。
	HLS bool `json:"hls,omitempty"`
	// v0.37.0: BT/磁力任务标志 + 磁力 URI (恢复/续传时重加共享 client)。
	BT     bool   `json:"bt,omitempty"`
	Magnet string `json:"magnet,omitempty"`
}

// NewManager: 创建任务管理器 (加载配置 + 恢复任务清单)。
func NewManager() (*Manager, error) {
	conf, err := LoadConfig()
	if err != nil {
		return nil, err
	}
	// v0.29.0 迁移: 静默自动添加模式已废除 (复制 ≠ 下载, 不点开始不跑流量)。
	// 旧配置 clipboard_auto=true 的用户升级后自动变成"弹添加框"模式 —— 检测
	// 动作保留 (monitor 置真), 行为变为点「开始下载」才创建任务。字段已从
	// Config 删除, 这里直接读原始 JSON 判断。
	if raw, rerr := os.ReadFile(ConfigPath()); rerr == nil {
		var legacy struct {
			ClipboardAuto bool `json:"clipboard_auto"`
		}
		if json.Unmarshal(raw, &legacy) == nil && legacy.ClipboardAuto {
			conf.ClipboardMonitor = true
			_ = conf.save()
		}
	}
	m := &Manager{
		conf: conf, cl: NewClient(), tasks: map[string]*task{},
		manifestPath: filepath.Join(filepath.Dir(ConfigPath()), "afd-client-tasks.json"),
		historyPath:  historyFilePath(),
	}
	conf.engineMu = &m.mu // v0.34.0: save 序列化与字段写入同锁 (见 config.save)
	m.cl.setSession(m.currentServer())
	m.applyRateLimit()
	m.loadManifest()
	m.loadHistory()
	go m.retryLoop()
	go m.speedLoop()         // v0.18.0: 计划限速巡回
	go m.queueScheduleLoop() // v0.37.0: 队列级周期调度巡回 (queue_schedule.go)
	m.applyProxy()           // v0.23.0: 代理设置生效 // v0.17.0: 自动重试巡回 (进程生命周期)
	return m, nil
}

// currentServer: 第一台已登录的服务器 (面板 API 走它)。
func (m *Manager) currentServer() Server {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conf.currentServer()
}

func (m *Manager) client() *Client { return m.cl }

// --- 设置 -------------------------------------------------------------------

// DownloadDir: 当前生效的下载目录。
func (m *Manager) DownloadDir() string {
	m.mu.Lock()
	dir := m.conf.DownloadDir
	m.mu.Unlock()
	if dir != "" {
		return dir
	}
	return DefaultDownloadDir()
}

// SetDownloadDir: 改默认下载目录 (空 = 回到系统默认)。
func (m *Manager) SetDownloadDir(dir string) error {
	m.mu.Lock()
	m.conf.DownloadDir = strings.TrimSpace(dir)
	m.mu.Unlock()
	return m.conf.save()
}

// SetMaxConcurrent: 同时下载的任务数上限 (0 = 不限)。
func (m *Manager) SetMaxConcurrent(n int) error {
	if n < 0 {
		n = 0
	}
	m.mu.Lock()
	m.conf.MaxConcurrent = n
	m.mu.Unlock()
	// v0.34.0: 上限调大立即 pump —— 旧版要等下一次 releaseSlot 才动,
	// 全部暂停态下调大上限队列纹丝不动。
	m.pump()
	return m.conf.save()
}

// adaptiveChunkSize: 大文件自适应段长 (v0.34.0 从 finalizeProbing 提出
// 共用) —— revalidateRemote 重建分段也要同款, 旧版回退到用户配置段长。
func adaptiveChunkSize(size int64, conns int, userChunk int64) int64 {
	eff := userChunk
	if size >= 64<<20 && conns > 0 {
		ideal := size / int64(conns)
		const maxChunk = int64(64 << 20)
		if ideal > maxChunk {
			ideal = maxChunk
		}
		if ideal > eff {
			eff = ideal
		}
	}
	return eff
}

// SetChunkMB: 分段大小 (MB)。只影响新建任务。
func (m *Manager) SetChunkMB(n int) error {
	switch {
	case n <= 0:
		n = 0
	case n > 64:
		n = 64
	}
	m.mu.Lock()
	m.conf.ChunkMB = n
	m.mu.Unlock()
	return m.conf.save()
}

// SetPinEntry: 锁定入口节点 (不跟随 302 到集群其它节点)。只影响新建任务。
func (m *Manager) SetPinEntry(on bool) error {
	m.mu.Lock()
	m.conf.PinEntry = on
	m.mu.Unlock()
	return m.conf.save()
}

// PinEntry: 当前锁定入口节点设置。
func (m *Manager) PinEntry() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conf.PinEntry
}

// Settings: 当前设置。
func (m *Manager) Settings() SettingsView {
	m.mu.Lock()
	v := SettingsView{
		DownloadDir:      m.conf.DownloadDir,
		MaxConcurrent:    m.conf.MaxConcurrent,
		ChunkMB:          m.conf.ChunkMB,
		PinEntry:         m.conf.PinEntry,
		SpeedLimitMBps:   m.conf.SpeedLimitMBps,
		SpeedSchedule:    m.conf.SpeedSchedule,
		CloseAction:      m.conf.CloseAction,
		ClipboardMonitor: m.conf.ClipboardMonitor,
		AfterDone:        m.conf.AfterDone,
		Theme:            m.conf.Theme,
		ThemeRGB:         m.conf.ThemeRGB,
		BGImage:          m.conf.BGImage,
		BGDim:            m.conf.BGDim,
		ConfirmDownload:  !m.conf.SkipConfirm,
		ConflictPolicy:   m.conflictPolicyLocked(),
		AutoCategory:     m.conf.AutoCategory,
		ProxyURL:         m.conf.ProxyURL,
		LibInlineButtons: m.conf.LibInlineButtons,
		DblClickAction:   m.conf.DblClickAction,
	}
	m.mu.Unlock()
	// 以下全部要拿 m.mu, 必须锁外调 (锁内调 = 自死锁, 四次教训 —— 新增视图
	// 字段时凡是带方法调用的, 一律挂在这里)
	v.AutoRetryMax = m.AutoRetryMax()
	v.SpeedNow = m.SpeedScheduleNow()
	v.Queues = m.Queues()
	v.SiteAuths = m.SiteAuths()
	if v.Theme == "" {
		v.Theme = "default"
	}
	if v.DownloadDir == "" {
		v.DownloadDir = DefaultDownloadDir()
	}
	if v.ChunkMB == 0 {
		v.ChunkMB = int(ChunkSize >> 20)
	}
	return v
}

// SetSpeedLimitMBps: 全局下载速度上限 (MB/s, 0 = 不限)。立即生效。
func (m *Manager) SetSpeedLimitMBps(n int) error {
	if n < 0 {
		n = 0
	}
	if n > 20000 {
		n = 20000
	}
	m.mu.Lock()
	m.conf.SpeedLimitMBps = n
	m.mu.Unlock()
	m.applyRateLimit()
	return m.conf.save()
}

// applyRateLimit: 把配置里的限速换算成令牌桶挂到下载客户端 (0 = 不限)。
// 计划限速 (v0.18.0) 非空时完全接管: 生效值 = 当前钟点命中的规则速率,
// 无命中 = 不限; 只有生效值变化才换令牌桶。
// v0.36.0: 已有桶时改走 SetRate 热更 —— 重建桶会重置余量 (tokens=burst),
// 每次改限速都白送一个满桶突发; SetRate 保留余量 (钳到新 burst), 限速
// 计划跨边界切换 (如 0→2MB/s) 不再瞬间超发。
func (m *Manager) applyRateLimit() {
	m.mu.Lock()
	n := m.conf.SpeedLimitMBps
	text := m.conf.SpeedSchedule
	m.mu.Unlock()
	effective := n
	if rules := parseSpeedSchedule(text); len(rules) > 0 {
		effective = effectiveSpeedMBps(rules, time.Now())
	}
	if m.appliedLimit.Swap(int64(effective)) == int64(effective) {
		return // 生效值没变, 别动在飞的令牌桶
	}
	if old := m.cl.limiter.Load(); old != nil {
		if effective > 0 {
			old.SetRate(int64(effective) << 20)
			return
		}
	}
	if effective > 0 {
		m.cl.setRateLimiter(NewRateLimiter(int64(effective) << 20))
	} else {
		m.cl.setRateLimiter(nil)
	}
}

// speedLoop: 计划限速巡回 —— 每 30s 重算生效限速, 跨过规则边界时换桶。
func (m *Manager) speedLoop() {
	tk := time.NewTicker(30 * time.Second)
	defer tk.Stop()
	for range tk.C {
		m.applyRateLimit()
	}
}

// SetSpeedSchedule: 设置计划限速规则文本 (每行 "HH:MM-HH:MM MB/s")。
// 空文本 = 清除计划, 回落全局限速。立即生效。
func (m *Manager) SetSpeedSchedule(text string) (int, error) {
	n := len(parseSpeedSchedule(text))
	m.mu.Lock()
	m.conf.SpeedSchedule = text
	m.mu.Unlock()
	m.applyRateLimit()
	_ = m.conf.save()
	return n, nil
}

// SpeedScheduleNow: 当前生效限速 (MB/s, 0 = 不限) —— 设置页展示用。
func (m *Manager) SpeedScheduleNow() int {
	m.mu.Lock()
	text := m.conf.SpeedSchedule
	n := m.conf.SpeedLimitMBps
	m.mu.Unlock()
	if rules := parseSpeedSchedule(text); len(rules) > 0 {
		return effectiveSpeedMBps(rules, time.Now())
	}
	return n
}

// CloseAction: 点窗口 X 的行为 ("" = ask)。
func (m *Manager) CloseAction() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conf.CloseAction == "" {
		return "ask"
	}
	return m.conf.CloseAction
}

// SetCloseAction: 设置点窗口 X 的行为 ("ask" | "tray" | "exit")。
func (m *Manager) SetCloseAction(s string) error {
	switch s {
	case "ask", "tray", "exit":
	default:
		return errors.New("无效的关闭行为: " + s)
	}
	m.mu.Lock()
	if s == "ask" {
		s = ""
	}
	m.conf.CloseAction = s
	m.mu.Unlock()
	return m.conf.save()
}

// ClipboardMonitor / SetClipboardMonitor: 剪贴板监视开关。
func (m *Manager) ClipboardMonitor() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conf.ClipboardMonitor
}

func (m *Manager) SetClipboardMonitor(on bool) error {
	m.mu.Lock()
	m.conf.ClipboardMonitor = on
	m.mu.Unlock()
	return m.conf.save()
}

// AfterDone / SetAfterDone: 下载完成后动作 ("" | "exit" | "shutdown")。
func (m *Manager) SetAfterDone(s string) error {
	switch s {
	case "", "exit", "shutdown":
	default:
		return errors.New("无效的完成后动作: " + s)
	}
	m.mu.Lock()
	m.conf.AfterDone = s
	m.mu.Unlock()
	return m.conf.save()
}

// SetTheme: 应用主题 ("default" | "light" | "black" | "custom")。
func (m *Manager) SetTheme(mode string) error {
	switch mode {
	case "default", "light", "black", "custom":
	default:
		return errors.New("无效的主题: " + mode)
	}
	m.mu.Lock()
	if mode == "default" {
		mode = ""
	}
	m.conf.Theme = mode
	m.mu.Unlock()
	return m.conf.save()
}

// ThemeRGB: custom 主题背景色 "R,G,B"。
func (m *Manager) ThemeRGB() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conf.ThemeRGB
}

// SetThemeRGB: 设置 custom 主题背景色 (格式 "R,G,B", 各 0-255)。
func (m *Manager) SetThemeRGB(rgb string) error {
	parts := strings.Split(strings.TrimSpace(rgb), ",")
	if len(parts) != 3 {
		return errors.New(`RGB 格式应为 "R,G,B"`)
	}
	for _, p := range parts {
		v, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || v < 0 || v > 255 {
			return errors.New("RGB 分量须为 0-255 的整数")
		}
	}
	m.mu.Lock()
	m.conf.ThemeRGB = rgb
	m.mu.Unlock()
	return m.conf.save()
}

// BGImage: 壁纸绝对路径 (空 = 无)。
func (m *Manager) BGImage() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conf.BGImage
}

// SetBGImage: 设置壁纸 (空串清除)。路径不存在会被拒绝, 防止误存失效路径。
// 反斜杠统一归一化为正斜杠 (Windows API 两者通吃, 正斜杠让配置文件在
// 手编时不再有 JSON 转义问题)。
func (m *Manager) SetBGImage(path string) error {
	path = strings.TrimSpace(path)
	if path != "" {
		path = strings.ReplaceAll(path, "\\", "/")
		if _, err := os.Stat(path); err != nil {
			return fmt.Errorf("图片不存在: %v", err)
		}
	}
	m.mu.Lock()
	m.conf.BGImage = path
	m.mu.Unlock()
	return m.conf.save()
}

// BGDim / SetBGDim: 壁纸暗化百分比 (0-90)。
func (m *Manager) SetBGDim(n int) error {
	if n < 0 {
		n = 0
	}
	if n > 90 {
		n = 90
	}
	m.mu.Lock()
	m.conf.BGDim = n
	m.mu.Unlock()
	return m.conf.save()
}

// conflictPolicyLocked: 生效的冲突策略 ("" = auto-rename)。调用方持锁。
func (m *Manager) conflictPolicyLocked() string {
	if m.conf.ConflictPolicy == "" {
		return "auto-rename"
	}
	return m.conf.ConflictPolicy
}

// ConfirmDownload / SetConfirmDownload: 下载前先探测确认 (默认开)。
func (m *Manager) ConfirmDownload() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.conf.SkipConfirm
}

func (m *Manager) SetConfirmDownload(on bool) error {
	m.mu.Lock()
	m.conf.SkipConfirm = !on
	m.mu.Unlock()
	return m.conf.save()
}

// ConflictPolicy / SetConflictPolicy: 重名文件策略 (auto-rename | overwrite | ask)。
func (m *Manager) ConflictPolicy() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conflictPolicyLocked()
}

func (m *Manager) SetConflictPolicy(s string) error {
	switch s {
	case "auto-rename", "overwrite", "ask":
	default:
		return errors.New("无效的冲突策略: " + s)
	}
	m.mu.Lock()
	if s == "auto-rename" {
		s = ""
	}
	m.conf.ConflictPolicy = s
	m.mu.Unlock()
	return m.conf.save()
}

// LibInlineButtons / SetLibInlineButtons: 文件库行内按钮显示策略。
//
// ""(=all) 行内显示全部按钮; "none" 行内只留勾选框 (操作走右键菜单/双击)。
func (m *Manager) LibInlineButtons() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conf.LibInlineButtons
}

func (m *Manager) SetLibInlineButtons(s string) error {
	switch s {
	case "", "all", "none":
	default:
		return errors.New("无效的行内按钮设置: " + s)
	}
	if s == "all" {
		s = "" // 与旧配置同义, 存空串
	}
	m.mu.Lock()
	m.conf.LibInlineButtons = s
	m.mu.Unlock()
	return m.conf.save()
}

// DblClickAction / SetDblClickAction: 文件库行双击动作。
//
// ""(=open) 打开文件; "folder" 打开所在文件夹; "none" 无动作。
func (m *Manager) DblClickAction() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conf.DblClickAction
}

func (m *Manager) SetDblClickAction(s string) error {
	switch s {
	case "", "open", "folder", "none":
	default:
		return errors.New("无效的双击动作设置: " + s)
	}
	if s == "open" {
		s = "" // 与旧配置同义, 存空串
	}
	m.mu.Lock()
	m.conf.DblClickAction = s
	m.mu.Unlock()
	return m.conf.save()
}

// ActiveCount: 下载中 + 排队 + 探测中的任务数 (退出警告/任务栏聚合用)。
func (m *Manager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, t := range m.tasks {
		if st := t.status(); st == "down" || st == "queued" || st == "probing" {
			n++
		}
	}
	return n
}

// humanBytes: 字节数人话化 (错误文案用)。
func humanBytes(n int64) string {
	const GB = 1 << 30
	const MB = 1 << 20
	const KB = 1 << 10
	switch {
	case n >= GB:
		return fmt.Sprintf("%.2f GB", float64(n)/GB)
	case n >= MB:
		return fmt.Sprintf("%d MB", n/MB)
	case n >= KB:
		return fmt.Sprintf("%d KB", n/KB)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// SetOnAllDone: 注册「下载完成后动作」回调 (app 层把它接到退出/关机)。
func (m *Manager) SetOnAllDone(fn func(action string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onAllDoneFn = fn
}

// maybeAfterDone: 任务完成路径调用 —— 没有任何"还在路上"的任务时触发一次
// 完成后动作 (暂停中的任务视为"还没完", 用户按住的不算完)。
// v0.35.5: blocked 判定补 probing (任务先行入列, 探测未定型) / scheduled
// (定时未到, 从未跑过) / 待自动重试的 error (下一轮会回来干活) —— 旧版
// 这三类不挡判定, 定时任务还没开始跑进程就被关掉/退出。
func (m *Manager) maybeAfterDone() {
	m.mu.Lock()
	act := m.conf.AfterDone
	blocked := false
	for _, t := range m.tasks {
		st := t.status() // t.mu (锁序 m.mu → t.mu, 与全库一致)
		if st == "down" || st == "queued" || st == "paused" || st == "probing" || st == "scheduled" {
			blocked = true
			break
		}
		if st == "error" {
			t.mu.Lock()
			pending := !t.retryAt.IsZero() // 待自动重试 = 还会回来; 终态失败不挡
			t.mu.Unlock()
			if pending {
				blocked = true
				break
			}
		}
	}
	fn := m.onAllDoneFn
	m.mu.Unlock()
	if act == "" || blocked || fn == nil {
		return
	}
	// 多个 worker 同时收工 → 只触发一次; 新任务启动时复位 (见 requestStart)
	if !m.afterDoneFired.CompareAndSwap(false, true) {
		return
	}
	go fn(act)
}

// chunkSize: 生效的分段大小 (字节)。
func (m *Manager) chunkSize() int64 {
	m.mu.Lock()
	mb := m.conf.ChunkMB
	m.mu.Unlock()
	if mb <= 0 {
		return ChunkSize
	}
	return int64(mb) << 20
}

// resolveOutDir: 出参为空 → 用设置的下载目录 (v0.6.0: 之前回落到进程 CWD,
// 文件全落在程序启动目录)。
func (m *Manager) resolveOutDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return m.DownloadDir()
	}
	return dir
}

// --- 会话 -------------------------------------------------------------------

// Session: 当前会话状态。
// 判据是"真的有凭据": web 会话 cookie 或面板签发的 API Key (v0.8.3
// 支持 API Key 直连 —— 浏览器面板里签发, 客户端免密码登录)。
func (m *Manager) Session() SessionView {
	m.mu.Lock()
	servers := make([]ServerView, 0, len(m.conf.Servers))
	for _, s := range m.conf.Servers {
		if s.Cookie == "" && s.Token == "" {
			continue
		}
		servers = append(servers, ServerView{URL: s.URL, User: s.User})
	}
	m.mu.Unlock()
	if len(servers) == 0 {
		return SessionView{Mode: "empty"}
	}
	return SessionView{Mode: "cluster", Servers: servers, Base: servers[0].URL, User: servers[0].User}
}

// RememberedURL: 上次用过的服务器地址 (登录页预填; 不是凭据)。
func (m *Manager) RememberedURL() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conf.RememberedURL
}

// Login: 登录并**追加**一台 AFD 服务器 (多服务器 —— 同一文件在多台 AFD 上
// 都存在时, 它们自动成为同一个任务的多个源)。
func (m *Manager) Login(base, user, pass string) (SessionView, error) {
	srv, err := m.cl.Login(base, user, pass)
	if err != nil {
		return SessionView{}, err
	}
	m.mu.Lock()
	replaced := false
	for i, s := range m.conf.Servers {
		if s.URL == srv.URL {
			m.conf.Servers[i] = srv
			replaced = true
			break
		}
	}
	if !replaced {
		m.conf.Servers = append(m.conf.Servers, srv)
	}
	m.conf.RememberedURL = ""
	cur := m.conf.currentServer()
	m.mu.Unlock()
	if err := m.conf.save(); err != nil {
		return SessionView{}, err
	}
	m.cl.setSession(cur)
	m.unauthorized.Store(false)
	m.refreshAfdCreds() // v0.35.5: 新凭证回挂存量任务 (旧任务带旧 Cookie 只会 401 循环)
	m.serverCardsAt.Store(0) // v0.36.1: 卡片缓存失效 (新会话的昵称/头像可能不同)
	return m.Session(), nil
}

// Disconnect: 断开指定服务器 (按地址 —— v0.5.0 用下标, 但下标来自过滤后的
// 列表, 与配置里的下标可能对不上, 会断错机器)。
func (m *Manager) Disconnect(base string) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	m.mu.Lock()
	var removed *Server
	servers := make([]Server, 0, len(m.conf.Servers))
	for _, s := range m.conf.Servers {
		if strings.TrimRight(s.URL, "/") == base {
			cp := s
			removed = &cp
			m.conf.RememberedURL = s.URL
			continue
		}
		servers = append(servers, s)
	}
	m.conf.Servers = servers
	cur := m.conf.currentServer()
	m.mu.Unlock()
	if removed != nil {
		// 通知服务器撤销会话 (best-effort)
		m.cl.LogoutServer(*removed)
	}
	m.cl.setSession(cur)
	_ = m.conf.save()
	m.serverCardsAt.Store(0) // v0.36.1: 服务器列表变了, 卡片缓存失效
}

// Logout: 断开全部服务器 (逐台通知服务器撤销会话)。
func (m *Manager) Logout() {
	m.mu.Lock()
	servers := append([]Server(nil), m.conf.Servers...)
	for _, s := range servers {
		if s.URL != "" {
			m.conf.RememberedURL = s.URL
			break
		}
	}
	m.conf.Servers = nil
	m.mu.Unlock()
	for _, s := range servers {
		m.cl.LogoutServer(s)
	}
	m.cl.setSession(Server{})
	_ = m.conf.save()
	m.serverCardsAt.Store(0) // v0.36.1: 缓存失效
}

// Unauthorized: 会话是否已过期 (UI 轮询据此弹回登录页)。
func (m *Manager) Unauthorized() bool { return m.unauthorized.Load() }

func (m *Manager) markUnauthorized() {
	// v0.33.0: 每次会话过期只发一次回调 —— 旧版无去重, 8 连接任务同一轮
	// 全部 401 时 session:expired 事件连发 N 次 (前端弹层/跳转跟着抖)。
	// re-login 清零 (Login) 后的下一次过期会再发, 语义不变。
	if m.unauthorized.Swap(true) {
		return
	}
	m.mu.Lock()
	fn := m.onUnauthorizedFn
	m.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// SetOnUnauthorized: 注册会话过期回调 (app 层; nil 安全)。
func (m *Manager) SetOnUnauthorized(fn func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onUnauthorizedFn = fn
}

// --- 任务清单 ---------------------------------------------------------------

// manifestDoneKeep: 清单里保留的 done 任务上限 (FIFO, 最老的先淘汰)。
// done 任务跨重启保留在列表 (IDM 同款), 但不能无限增长。
const manifestDoneKeep = 50

func (m *Manager) saveManifest() {
	// 清单可能被多线程写 (建任务 / 任务完成 / 移除) —— 串行化 + 原子改名,
	// 否则重启后任务清单整个丢掉。取快照与写盘在同一把锁里 (同 saveState)。
	m.manifestMu.Lock()
	defer m.manifestMu.Unlock()

	m.mu.Lock()
	type mo struct {
		e    manifestEntry
		done bool
	}
	var all []mo
	for _, id := range m.order {
		t, ok := m.tasks[id]
		if !ok {
			continue
		}
		// v0.30.0: done 任务也登记 (断点状态文件已清, size/sha 单独带上)。
		// status() 必须在 t.mu.Lock 之前调用 —— status 内部拿 t.mu, 锁内
		// 再调 = 不可重入自死锁 (v0.29.1→0.30.0 开发中踩过)。
		isDone := t.status() == "done"
		t.mu.Lock()
		e := manifestEntry{
			ID: t.id, Name: t.name, RelPath: t.relPath,
			OutDir: filepath.Dir(t.outPath), Conns: t.conns, Stream: t.stream,
			ChunkSize: t.chunkSize, StartAt: t.startAt,
			Queue: t.queue, ExpectSHA: t.expectSHA256,
			HLS: len(t.hls) > 0,
			BT: t.bt, Magnet: t.magnet, // v0.37.0: BT 任务标志与磁力链
		}
		if isDone {
			e.Done = true
			e.Size = t.size
			e.SHA = t.sha256Hex
		} else if t.size > 0 {
			// v0.35.1: 未完成任务也记 size —— 状态文件缺失/损坏时, 恢复靠
			// 清单里的真实大小, 不会因"大小未知"降级成单流重下整个文件。
			e.Size = t.size
		}
		// v0.30.1: sources/nameMap 快照进锁内 —— t.sources 是 finalizeProbing
		// 在 t.mu 下整体替换的切片, 锁外读 = slice 头撕裂读 (可越界)
		for _, s := range t.sources {
			e.Sources = append(e.Sources, s.src.stripCredentials())
		}
		e.NameMap = t.nameMap
		t.mu.Unlock()
		t.mu.Lock()
		for h := range t.blocked {
			e.BlockedHosts = append(e.BlockedHosts, h)
		}
		t.mu.Unlock()
		// 各源贡献快照 (map 无序, 按 label 字母序稳定输出)
		t.statMu.Lock()
		for label, st := range t.perNode {
			e.PerNode = append(e.PerNode, NodeStatView{Label: label, Bytes: st.bytes.Load(), Segs: st.segs.Load()})
		}
		t.statMu.Unlock()
		sort.Slice(e.PerNode, func(i, j int) bool { return e.PerNode[i].Label < e.PerNode[j].Label })
		all = append(all, mo{e: e, done: isDone})
	}
	m.mu.Unlock()

	// done FIFO: 只保留最近 manifestDoneKeep 个 (超出的自然退到历史页)
	kept := 0
	var out []manifestEntry
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].done {
			kept++
			if kept > manifestDoneKeep {
				continue
			}
		}
		out = append(out, all[i].e)
	}
	// 反转回 order 顺序
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}

	b, _ := json.MarshalIndent(out, "", "  ")
	// v0.35.5: 写盘失败带一次重试 (Windows AV/索引器瞬时占用) —— 此前完全
	// 静默, 磁盘满等硬失败时清单丢失无从察觉。
	if hook := manifestWriteHook.Load(); hook != nil {
		(*hook)() // 测试钩子: 统计实际落盘次数 (生产 nil)
	}
	_ = writeFileAtomicRetry(m.manifestPath, b)
}

// manifestWriteHook: 测试钩子 (saveManifest 每次实际落盘前调用; 生产 nil)。
var manifestWriteHook atomic.Pointer[func()]

// saveManifestDebounced: 高频路径的清单写合并 (v0.36.0) —— 批量导入 100
// 条任务此前每条触发一次全量清单写 (含全部任务的段表快照), IO 放大 N×M。
// 防抖 150ms 合并, 单飞定时器醒来时读到的一定是最新状态; 唤醒后到达的
// 新调用会重新起定时器 (swap 在写之后 → 不丢)。崩溃窗口 ≤150ms, 只影响
// 非关键路径 —— 关键路径 (Remove/done 登记) 保持同步 saveManifest。
// 单飞标志挂在 Manager 上 (全局标志会跨 Manager 实例互相吞写 —— 测试里
// 多实例并存踩过)。
func (m *Manager) saveManifestDebounced() {
	if m.manifestDebPending.Swap(true) {
		return
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		m.saveManifest()
		m.manifestDebPending.Store(false)
	}()
}

// loadManifest: 恢复上次未完成的任务 (暂停态, 等待用户点「继续」)。
//
// v0.5.0 的清单不记源 —— 恢复出来的任务 sources 为空, 一续传就报
// 「所有源均不可用」, 断点续传形同虚设。v0.6.0 起清单记源 (不含凭证),
// 恢复时按服务器地址重新挂凭证。
func (m *Manager) loadManifest() {
	b, err := os.ReadFile(m.manifestPath)
	if err != nil {
		return
	}
	var entries []manifestEntry
	if json.Unmarshal(b, &entries) != nil {
		return
	}
	for _, e := range entries {
		rel := e.RelPath
		if rel == "" {
			rel = e.Name
		}
		// v0.31.0: 路径穿越守卫 —— 导入的清单是外部数据, rel 里的 ../ 或
		// 绝对路径会把半截文件写到任意位置 (实现文件即执行)。非法条目跳过。
		if _, err := cleanRelPath(rel); err != nil {
			continue
		}
		outPath := filepath.Join(e.OutDir, filepath.FromSlash(rel))
		id := e.ID
		if id == "" {
			id = fmt.Sprintf("r%03d", m.counter.Add(1))
		}
		m.mu.Lock()
		if _, dup := m.tasks[id]; dup {
			// v0.25.4: 同 ID 已在内存 (导入清单重复执行/清单与内存双写) →
			// 跳过, 别让 m.order 出现重复条目。
			m.mu.Unlock()
			continue
		}
		m.mu.Unlock()

		// v0.37.0: BT 任务恢复 —— 占位段形态 (size 从清单带出, GotInfo 前为
		// 0), 暂停等用户继续; magnet 缺失 = 无法续传, 只能暂停态等用户移除
		// 重加。done 的 BT 任务同样按占位段 done 恢复 (restoredDone 兜底)。
		if e.BT {
			chs := []chunk{{start: 0, end: 0}}
			if e.Done {
				for i := range chs {
					chs[i].done = true
				}
			}
			t := m.newTask(id, e.Name, rel, outPath, e.Conns, nil, e.Size, chs)
			t.bt = true
			t.magnet = e.Magnet
			t.chunkSize = e.ChunkSize
			t.expectSHA256 = e.ExpectSHA
			t.launchedOnce = true
			t.paused = true
			if e.Done {
				t.restoredDone = true // status() 显式 done (占位段判定兜底)
				t.doneBytes.Store(e.Size)
				t.sha256Hex = e.SHA
			}
			m.mu.Lock()
			m.tasks[id] = t
			m.order = append(m.order, id)
			m.mu.Unlock()
			continue
		}

		// v0.30.0: done 任务恢复 —— 全段 done 态, 不重下 (断点状态文件完成
		// 时已清, size/sha 从清单带出)。paused 置真无碍: status() 的 done
		// 判定在 paused 之前; Resume 对 done 任务有守卫, 不会被误重跑。
		// v0.30.1: Size==0 (HLS 任务总大小未知 / 0 字节文件) 也按 done 恢复
		// —— 旧守卫 Size>0 把它们漏进普通恢复路径, 降级成单流任务后点继续
		// 会用 m3u8 文本覆盖已完成的成品 (数据丢失)。
		if e.Done {
			chs := buildChunks(e.Size, e.ChunkSize)
			if e.Size > 0 && len(chs) == 0 {
				chs = buildChunks(e.Size, 8<<20)
			}
			if len(chs) == 0 {
				// Size==0: 单占位段撑起 allDone 判定 (status() → done)
				chs = []chunk{{start: 0, end: 0, done: true}}
			}
			for i := range chs {
				chs[i].done = true
			}
			t := m.newTask(id, e.Name, rel, outPath, e.Conns, m.reattachSources(e.Sources), e.Size, chs)
			t.chunkSize = e.ChunkSize
			t.nameMap = e.NameMap
			t.sha256Hex = e.SHA
			t.expectSHA256 = e.ExpectSHA // v0.30.1: ✓/✗ 校验徽标重启不丢
			t.stream = e.Stream          // v0.30.1: 类型标签不失真
			t.restoredDone = true        // v0.30.1: status() 显式 done (HLS/0 字节判定兜底)
			t.doneBytes.Store(e.Size)
			t.paused = true
			t.launchedOnce = true
			for _, pn := range e.PerNode {
				if pn.Label == "" {
					continue
				}
				stt := t.statFor(pn.Label, pn.Host)
				stt.bytes.Store(pn.Bytes)
				stt.segs.Store(pn.Segs)
			}
			m.mu.Lock()
			m.tasks[id] = t
			m.order = append(m.order, id)
			m.mu.Unlock()
			continue
		}

		st := loadState(outPath)
		var size int64
		var done int64
		for _, ch := range st.Chunks {
			size += ch.End - ch.Start + 1
			if ch.Done {
				done += ch.End - ch.Start + 1
			}
		}
		// v0.34.0: HLS 段表的 start/end 是段索引, 字节求和 = 段数 (无意义);
		// 真实大小未知 (0), 由 rebuildHLS 重拉播放列表后恢复。绝不能降级
		// 单流 —— 那会把 m3u8 文本当文件写进 .ts 覆盖半成品 (P1 审计项)。
		if e.HLS {
			size = 0
		}
		// v0.34.0: 单流占位段识别 —— 旧版清单的 Stream 标志在探测定型前
		// 落盘 (finalizeProbing 翻转后未回写), 单流任务会带着 {0,0} 占位段
		// 恢复成"size=1 的分段任务", 探测失败时续传产出 1 字节假完成。
		if !e.HLS && !e.Done && len(st.Chunks) == 1 &&
			st.Chunks[0].Start == 0 && st.Chunks[0].End == 0 && !st.Chunks[0].Done {
			e.Stream = true
		}
		if e.Stream {
			// 单流的真实大小在状态文件里 (finalizeProbing 回填过 t.size)
			size = st.Size
		}
		// v0.25.3: manifest 登记的任务一律恢复, 不再因无断点蒸发 ——
		// ① stream 任务 size 未知合法 (下载到 EOF);
		// ② 从未出字节的分段任务 (断点文件缺失/空) → 降级单流恢复
		//    (size 未知, 用户点继续即下载; 多源能力本就来自单 URL 场景不损失)。
		if size == 0 {
			size = st.Size
		}
		// v0.35.1: 清单里的 size 兜底 —— 状态文件缺失/损坏时, 用清单记录
		// 的真实大小重建段表 (不再因"大小未知"降级单流, 整文件重下)。
		if size == 0 && e.Size > 0 && !e.HLS {
			size = e.Size
			st.Chunks = make([]chunkState, 0, 1)
			st.Size = e.Size
			// 段表按清单里的段长重建 (下面统一走 newTask 路径, 不重复建任务代码)
			if e.ChunkSize > 0 {
				for off := int64(0); off < size; off += e.ChunkSize {
					end := off + e.ChunkSize - 1
					if end > size-1 {
						end = size - 1
					}
					st.Chunks = append(st.Chunks, chunkState{Start: off, End: end})
				}
			}
		}
		if size == 0 && !e.Stream && !e.HLS {
			e.Stream = true
		}
		// v0.34.0: 外来清单的 Conns 不钳制 → 恢复后 0 worker 僵尸 (下载中
		// 但永不推进也无报错)。createTask 有钳制, 恢复路径补上同款。
		conns := e.Conns
		if conns < 1 {
			conns = 1
		}
		if conns > MaxConnsPerTask {
			conns = MaxConnsPerTask
		}
		t := m.newTask(id, e.Name, rel, outPath, conns, m.reattachSources(e.Sources), size, engineChunks(st))
		t.stream = e.Stream
		t.hlsResume = e.HLS // v0.34.0: launch 早期重拉播放列表重建段表 (rebuildHLS)
		t.chunkSize = e.ChunkSize
		t.nameMap = e.NameMap
		t.startAt = e.StartAt        // v0.20.0: 定时恢复
		t.queue = e.Queue            // v0.23.0: 队列恢复
		t.validator = st.Validator   // v0.25.4: 续传变更校验串 (断点状态里带出)
		t.expectSHA256 = e.ExpectSHA // v0.25.4: 预期指纹重启不丢
		t.launchedOnce = true        // v0.25.4: 重启前跑过 → 恢复后的首次继续也做续传校验
		for _, h := range e.BlockedHosts {
			if t.blocked == nil {
				t.blocked = map[string]bool{}
			}
			t.blocked[h] = true
		}
		if m.PinEntry() && len(t.sources) > 0 {
			t.pinHost = sourceHost(t.sources[0].src)
		}
		t.doneBytes.Store(done)
		// 恢复各源贡献统计 (来源页/分段条重启不归零)
		for _, pn := range e.PerNode {
			if pn.Label == "" {
				continue
			}
			stt := t.statFor(pn.Label, pn.Host)
			stt.bytes.Store(pn.Bytes)
			stt.segs.Store(pn.Segs)
		}
		t.paused = true // 恢复出来的任务不自动跑, 等用户点继续
		m.mu.Lock()
		m.tasks[id] = t
		m.order = append(m.order, id)
		m.mu.Unlock()
	}
}

// reattachSources: 给恢复出来的 afd 源重新挂上会话凭证 (按服务器地址匹配)。
func (m *Manager) reattachSources(sources []Source) []Source {
	if len(sources) == 0 {
		return nil
	}
	servers := m.loggedServers()
	out := make([]Source, 0, len(sources))
	for _, s := range sources {
		if s.Kind == "afd" {
			for _, srv := range servers {
				if strings.HasPrefix(s.URL, strings.TrimRight(srv.URL, "/")+"/") {
					s.Cookie = srv.Cookie
					s.Token = srv.Token
					break
				}
			}
		}
		out = append(out, s)
	}
	return out
}

// refreshAfdCreds: 登录成功后把最新会话凭证回挂到存量任务的 afd 源上
// (v0.35.5: 旧版只在清单恢复时调 reattachSources —— 会话过期→重新登录后,
// 已有任务的源仍带旧 Cookie/Token, 后续抓取 401 循环直至源停用/重试耗尽,
// 只能删任务重加)。Cookie/Token 写在 t.mu 下; 分段/单流 worker 每轮
// attempt 在 t.mu 下取 src 快照再传值 —— 两侧配对无竞态。pickSource/
// servingLabel 等只读 src.URL/Label (刷新不写这两个字段), 沿用既有约定;
// probing 任务跳过 (探测 goroutine 在锁外读 ss.src, 其凭证是创建时刻的
// 新鲜快照, 无刷新需求)。
func (m *Manager) refreshAfdCreds() {
	m.mu.Lock()
	servers := append([]Server(nil), m.conf.Servers...)
	tasks := make([]*task, 0, len(m.order))
	for _, id := range m.order {
		if t := m.tasks[id]; t != nil {
			tasks = append(tasks, t)
		}
	}
	m.mu.Unlock()
	for _, t := range tasks {
		t.mu.Lock()
		if t.probing {
			t.mu.Unlock()
			continue
		}
		changed := false
		for _, ss := range t.sources {
			if ss.src.Kind != "afd" {
				continue
			}
			for _, srv := range servers {
				if strings.HasPrefix(ss.src.URL, strings.TrimRight(srv.URL, "/")+"/") {
					if ss.src.Cookie != srv.Cookie || ss.src.Token != srv.Token {
						ss.src.Cookie = srv.Cookie
						ss.src.Token = srv.Token
						changed = true
					}
					break
				}
			}
		}
		t.mu.Unlock()
		if changed {
			t.logf("会话已刷新: afd 源凭证回挂")
		}
	}
}

// --- 任务 -------------------------------------------------------------------

// newTask: 建一个任务 (不启动)。
func (m *Manager) newTask(id, name, relPath, outPath string, conns int, sources []Source, size int64, chunks []chunk) *task {
	states := make([]*sourceState, 0, len(sources))
	for _, s := range sources {
		states = append(states, &sourceState{src: s, size: size})
	}
	ctx, cancel := context.WithCancel(context.Background())
	t := &task{
		id: id, name: name, relPath: relPath, outPath: outPath, conns: conns, sources: states,
		size: size, chunks: chunks, chunkSize: ChunkSize,
		created: time.Now(), perNode: map[string]*nodeStat{},
		reconGate: make(chan struct{}),
		ctx:       ctx, cancel: cancel,
	}
	return t
}

// status: 任务状态。
func (t *task) status() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	// v0.30.1: 清单恢复的 done 任务 (HLS/0 字节文件的 done 判定对 size=0
	// 不成立) —— 显式标志, 且恢复任务永不被误重跑。
	if t.restoredDone {
		return "done"
	}
	if t.errStr != "" {
		return "error"
	}
	// v0.20.0: 定时未到且从未开始 → scheduled (排队检查之前; 启动过一次
	// 就不算 —— 失败/暂停回炉的任务不再是定时态)
	if !t.startAt.IsZero() && t.startAt.After(time.Now()) && t.startedAt.IsZero() {
		return "scheduled"
	}
	// v0.25.5: 源探测还在后台跑 —— 任务已入列 (IDM 语义: 点下载列表立刻
	// 有行), 探测定型后自动转排队/下载。
	if t.probing {
		return "probing"
	}
	if t.queued {
		return "queued"
	}
	var done int64
	allDone := len(t.chunks) > 0
	for i := range t.chunks {
		if t.chunks[i].done {
			done += t.chunks[i].end - t.chunks[i].start + 1
		} else {
			allDone = false
		}
	}
	// v0.24.0: HLS 任务 size 未知 (按段计) —— 全段写入即完成。
	// v0.25.4: 单流任务回归统一的 allDone 判据。v0.25.2 引入的
	// `t.stream && t.size == 0` 让 size 未知的单流任务**任何时刻**都报 done
	// (排队中/暂停中/刚开始全中招): 界面秒变"已完成"、"完成后关机"在任务
	// 还在跑时就触发、重启恢复的任务被 Resume 的 done 守卫拒绝而永远无法
	// 继续。流任务的占位段在下载成功时才置 done, allDone 天然覆盖; 下载
	// 成功时若 size 未知会以实收回填 t.size, 占位段 {0,0} 只记 1 字节,
	// 所以流任务必须走 allDone 而不是 done>=size。
	// v0.37.0: BT 任务同占位段语义 —— btWorker 完成 (成品搬移到 outPath)
	// 时才置 done; doneBytes 是 anacrolix 的 BytesCompleted, 占位段字节
	// 账不参与 (对齐 HLS 的"段 done 即完成")。
	if (t.size > 0 && done >= t.size) || (len(t.hls) > 0 && allDone) || (t.stream && allDone) || (t.bt && allDone) {
		return "done"
	}
	if t.paused {
		return "paused"
	}
	return "down"
}

// launch: 起一轮 worker (分段模式或单流模式)。
// launch: 起一轮 worker (分段模式或单流模式)。
// pauseSeq: 槽位授予方的暂停世代快照 —— 用户在授予→临界区之间按了暂停
// (HLS 重建最长 20s) 则不复活起跑, 见 pauseSeq 字段注释 (v0.35.5)。
func (t *task) launch(m *Manager, pauseSeq int64) {
	// v0.34.0: HLS 恢复任务先重建段表 (重拉播放列表) —— 重建失败置 error
	// 直接返回, 绝不落进普通分段/单流路径 (那会把 m3u8 文本当文件写进
	// .ts 覆盖半成品, P1 审计项)。此刻无存活 worker, 独占访问安全。
	if !t.rebuildHLS(m) {
		// v0.35.5: 重建失败早退也要收尾 —— pump 在临界区里已置 running+占槽
		// (见 pump 内 v0.30.1 注释), 直接 return 会留僵尸: running/slotHeld
		// 永久残留, 后续 requestStart (retryLoop 巡回/手动继续) 命中
		// running==true 只记 resumeReq, 而此路径无 worker 退出可消费它 ——
		// 任务永久卡死 + m.active 永占一个并发槽。对齐 removed 早退的清理;
		// resumeReq 一并清掉 (重试已由 rebuildHLS 的 scheduleAutoRetry 安排,
		// 或用户手动继续 —— 两者都会以 running=false 重走 launch)。
		t.mu.Lock()
		t.running = false
		t.queued = false
		t.resumeReq = false
		t.mu.Unlock()
		m.releaseSlot(t)
		return
	}
	t.mu.Lock()
	if t.removed {
		t.mu.Unlock()
		m.releaseSlot(t)
		return
	}
	// v0.25.4: 新一代开始前清掉所有段的 busy 占用。旧代 worker 在
	// runChunk 的 stale 检查处退出时可能来不及归还 (见该处注释), 漏一个
	// busy 段 = 新 worker 永远领不到它 = 任务卡在差一段且不报错不完成。
	for i := range t.chunks {
		t.chunks[i].busy = false
	}
	// v0.35.5: 窗口暂停守卫 —— 授予后用户按了暂停 (世代已变) 则不复活
	// 起跑, 还槽保持 paused; 世代未变时这里的 paused 只可能是队列停车
	// 标记 (acquireSlot 满) / 上一轮暂停, 启动意愿成立, 清掉。
	if t.pauseSeq.Load() != pauseSeq {
		t.running = false
		t.resumeReq = false
		t.mu.Unlock()
		m.releaseSlot(t)
		return
	}
	t.paused = false
	t.errStr = ""
	t.queued = false
	t.running = true
	// v0.37.0: BT 任务不做续传校验 (无远端可探; anacrolix 自带 piece 校验)
	revalidate := t.launchedOnce && !t.stream && !t.bt && len(t.hls) == 0 && len(t.sources) > 0
	t.launchedOnce = true
	t.launchedAt = time.Now()
	if t.startedAt.IsZero() {
		t.startedAt = time.Now() // 首次开始 (继续/恢复不重置)
	}
	t.gen++
	gen := t.gen
	conns := t.conns
	isBT := t.bt
	t.mu.Unlock()
	if isBT {
		t.logf("开始 BT/磁力下载") // v0.37.0 (conns 仅展示, swarm 连接数由 anacrolix 管)
	} else {
		t.logf("开始下载 (%d 连接, %d 源)", conns, len(t.sources)) // v0.25.0
	}

	// v0.25.4 续传校验 (IDM 核心安全网): 不是首轮启动的分段任务, 先探测
	// 远端文件是否变更 (大小 / ETag / Last-Modified)。变更 = 按旧偏移续写
	// 会拼出一个前半旧文件后半新文件的损坏物 —— 断点作废重下。同步执行:
	// 此刻上一代 worker 必已全部退出 (launch 只在 t.running=false 或上一轮
	// finisher 里被调), 无并发写 chunks 的风险; 校验自身 ≤8s, 换来的
	// 是"续传永不写坏文件"。
	if revalidate {
		t.revalidateRemote(m)
	}

	cl := m.client()
	var wg sync.WaitGroup
	if isBT {
		// v0.37.0: BT 任务单 worker (共享 anacrolix client 内部自管连接,
		// conns 仅作展示) — 不进分段/单流/HLS worker 池。
		wg.Add(1)
		go func() {
			defer wg.Done()
			t.btWorker(m, gen)
		}()
	} else {
		if len(t.hls) > 0 {
			// v0.30.3: HLS worker 数记账 —— 写入者据此判断"还有没有在飞 worker",
			// 全部 worker 失败退出时写入者不再永远卡在 cond.Wait (死锁修复)
			t.hlsWorkers.Store(int64(conns))
		}
		for w := 0; w < conns; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if t.stream {
					t.streamWorker(m, cl, gen)
					return
				}
				if len(t.hls) > 0 {
					t.hlsWorker(m, cl, gen)
					return
				}
				t.worker(m, cl, gen)
			}()
		}
		if len(t.hls) > 0 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				t.hlsWriterLoop(m, cl, gen) // v0.24.0: HLS 按序写入者
			}()
		}
	}
	go func() {
		wg.Wait()
		t.closeFile() // v0.17.0: 复用句柄随 worker 池收尾关闭 (再启动会重开)
		// v0.17.0: 收尾强制落盘 —— 防抖尾部可能还挂着 (最后完成的段走
		// saveStateDebounced), worker 已全部退出此刻状态最完整, 同步写一次
		// 兜住暂停/失败/完成的所有退出路径; completed 任务由
		// cleanupStateIfDone 删文件 (stateGone 挡住写回)。
		t.saveState()
		// v0.25.4: 累计本轮活跃时长 (已用时间/平均速度的基准, 只计下载中)
		t.mu.Lock()
		if !t.launchedAt.IsZero() {
			t.activeNanos.Add(int64(time.Since(t.launchedAt)))
			t.launchedAt = time.Time{}
		}
		t.running = false
		done := len(t.chunks) > 0
		for i := range t.chunks {
			if !t.chunks[i].done {
				done = false
				break
			}
		}
		resume := t.resumeReq && !t.removed && !done
		if resume {
			t.resumeReq = false
		}
		t.mu.Unlock()
		if done {
			// v0.25.4: 完成收尾统一到这里 (单点)。旧版放在 worker 的
			// claimChunk allDone 分支 —— 收尾时所有空闲 worker 都会同时
			// 看见 allDone, 8 连接的任务把历史/清单/哈希各记 8 遍。
			t.cleanupStateIfDone()
			// v0.30.1: 移除与完成竞态守卫 —— 用户刚删掉的任务不再入账历史/
			// 起哈希/触发"完成后关机" (记录会指向已删/删不掉的文件)。
			t.mu.Lock()
			removed := t.removed
			// v0.34.0: done 压倒陈旧错误 —— 竞态残留的 errStr 不清会: 状态
			// 显 error + retryAt 到点空转一轮 + 历史重复入账 (旧条目 SHA 空)。
			t.errStr = ""
			t.retryAt = time.Time{}
			// v0.34.0: HLS 实收字节回填 (t.size 恒 0 → 历史/清单 Size=0)
			if len(t.hls) > 0 && t.size == 0 {
				t.size = t.hlsDone
			}
			t.mu.Unlock()
			if !removed {
				m.saveManifest()   // 任务完成 → 登记 (v0.30.0: done 也进清单)
				m.recordHistory(t) // v0.20.0: 下载历史归档
				// v0.34.0: 哈希起算挪到历史之后 —— 旧版 startHashing 先行,
				// 小文件的哈希协程早于 recordHistory 跑完时回填落空 (SHA 永空)
				t.startHashing(m)
				m.maybeAfterDone()
			}
			t.finished.Store(true) // v0.25.4: 收尾完成信号 (历史/哈希可观测)
		}
		if resume {
			// 暂停后马上点了继续 → 直接接上新一轮 (槽位不还)。
			// v0.34.0: running 复检 —— requestStart 可能已在 running=false
			// 的间隙抢先 launch (双击继续 × finisher 接力竞态), 那一轮就是
			// "继续"; 再 launch 一次 = 两代并存, 旧代收尾覆盖新代状态。
		t.mu.Lock()
		running := t.running
		seq := t.pauseSeq.Load() // v0.35.5: 接力起跑的暂停世代快照
		t.mu.Unlock()
		if !running {
			t.launch(m, seq)
		}
		return
		}
		m.releaseSlot(t)
	}()
}

// revalidateRemote: 续传校验 —— 探测首源, 比对大小与变更校验串
// (ETag / Last-Modified)。文件已变更 → 断点作废重下; 探测失败 → 按现有
// 断点继续 (可能只是网络抖动, IDM 同语义: 连不上就重试, 不冤枉断点)。
func (t *task) revalidateRemote(m *Manager) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	t.mu.Lock()
	src := t.sources[0].src // v0.35.5: t.mu 下取快照 (凭证刷新并发写 ss.src)
	t.mu.Unlock()
	p, err := m.client().probeSource(ctx, src)
	if err != nil {
		t.logf("续传校验: 探测失败 (%v), 按现有断点继续", errText(err))
		return
	}
	t.mu.Lock()
	oldSize := t.size
	oldValidator := t.validator
	changed := (p.size > 0 && oldSize > 0 && p.size != oldSize) ||
		(p.validator != "" && oldValidator != "" && p.validator != oldValidator)
	if changed {
		t.size = p.size
		t.validator = p.validator
		t.chunks = buildChunks(p.size, adaptiveChunkSize(p.size, t.conns, t.chunkSize)) // v0.34.0: 与 finalizeProbing 同款自适应段长
		t.doneBytes.Store(0)
		for _, ss := range t.sources {
			ss.size = p.size
		}
	}
	t.mu.Unlock()
	if changed {
		t.logf("续传校验: 服务器文件已变更 (原 %s → 现 %s), 断点已重置",
			humanBytes(oldSize), humanBytes(p.size))
		t.saveState()
	}
}

// rebuildHLS: 跨重启 HLS 恢复任务的段表重建 (launch 早期调用, 此刻无存活
// worker, 独占访问安全)。已完成段是严格前缀 (写入者按序落盘), 接续写;
// 播放列表已变更 → 旧偏移不再对应, 断点与半成品作废全量重下。
// 返回 false = 重建失败, 任务已置 error (launch 直接返回, 不起 worker)。
func (t *task) rebuildHLS(m *Manager) bool {
	t.mu.Lock()
	resume := t.hlsResume && len(t.hls) == 0
	t.mu.Unlock()
	if !resume {
		return true
	}
	if len(t.sources) == 0 {
		t.mu.Lock()
		t.hlsResume = false
		t.mu.Unlock()
		return true // 无源任务交给既有失败路径
	}
	t.mu.Lock()
	src := t.sources[0].src // v0.35.5: t.mu 下取快照 (凭证刷新并发写 ss.src)
	t.mu.Unlock()
	// v0.36.0: 播放列表请求带源凭证/站点认证头
	pl, err := m.client().fetchHLSPlaylistSrc(src)
	if err != nil {
		t.mu.Lock()
		t.errStr = fmt.Sprintf("HLS 播放列表拉取失败: %v (HLS 任务不按普通文件续传, 请重试或重新添加)", errText(err))
		t.paused = true
		t.hlsResume = true // 保留待重建标志, 下次继续再试
		t.mu.Unlock()
		t.saveState()
		t.scheduleAutoRetry(m.AutoRetryMax())
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(pl.Segments) == len(t.chunks) {
		// 播放列表未变: 接续写。写入偏移 = 半成品实际大小 (段按序追加;
		// 崩溃窗口内多写的尾字节由重写下一段同偏移覆盖, 幂等)。
		t.hls = pl.Segments
		seq := 0
		for seq < len(t.chunks) && t.chunks[seq].done {
			seq++
		}
		t.hlsSeq = seq
		t.hlsDone = 0
		if fi, serr := os.Stat(t.outPath); serr == nil {
			t.hlsDone = fi.Size()
		}
		t.doneBytes.Store(t.hlsDone)
		t.logf("HLS 断点恢复: %d/%d 段已在盘, 从 %s 处续写", seq, len(t.chunks), humanBytes(t.hlsDone))
	} else {
		// 播放列表已变 (VOD 静态不应发生; 变了 = 旧段表整体作废) ——
		// 清半成品与断点, 全量重下 (偏移不对应, 续写必坏)。
		old := len(t.chunks)
		t.hls = pl.Segments
		t.chunks = buildHLSChunks(len(pl.Segments))
		t.hlsSeq = 0
		t.hlsDone = 0
		t.hlsBuf = nil
		t.doneBytes.Store(0)
		_ = os.Remove(t.outPath)
		_ = os.Remove(t.outPath + stateSuffix)
		t.stateGone = true
		t.logf("HLS 播放列表已变更 (%d → %d 段), 断点作废重下", old, len(pl.Segments))
	}
	t.hlsResume = false
	return true
}

// runWorker: 统一入口 (留作扩展点)。
func (m *Manager) concurrencyLimit() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.concurrencyLimitLocked()
}

func (m *Manager) concurrencyLimitLocked() int {
	if m.conf.MaxConcurrent <= 0 {
		return 999 // 不限
	}
	return m.conf.MaxConcurrent
}

// acquireSlot: 拿一个并发槽位 (拿不到就排队)。
// queueLimit: 队列并发上限 (0 = 不限)。main 队列沿用全局 MaxConcurrent 语义。
func (m *Manager) queueLimit(name string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.queueLimitLocked(name)
}

func (m *Manager) queueLimitLocked(name string) int {
	for _, q := range m.conf.Queues {
		if q.Name == name {
			return q.MaxConcurrent
		}
	}
	if name == "main" {
		return m.concurrencyLimitLocked() // 全局并发 = main 队列 (向后兼容)
	}
	return 0
}

// qActiveOf: 队列在跑任务数 (m.mu 必须已持有)。
func (m *Manager) qActiveOf(name string) int {
	if m.qActive == nil {
		return 0
	}
	return m.qActive[name]
}

func (m *Manager) acquireSlot(t *task) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t.slotHeld {
		return true
	}
	if m.active >= m.concurrencyLimitLocked() {
		return false // 全局总闸 (所有队列合计)
	}
	if n := m.queueLimitLocked(t.queueName()); n > 0 && m.qActiveOf(t.queueName()) >= n {
		return false // 该队列已满 (0 = 不限)
	}
	m.active++
	t.slotHeld = true
	if m.qActive == nil {
		m.qActive = map[string]int{}
	}
	m.qActive[t.queueName()]++
	return true
}

// releaseSlot: 归还槽位并给排队任务让位。
func (m *Manager) releaseSlot(t *task) {
	needPump := false
	m.mu.Lock()
	if t.slotHeld {
		t.slotHeld = false
		m.active--
		if m.qActive == nil {
			m.qActive = map[string]int{}
		}
		if m.qActive[t.queueName()] > 0 {
			m.qActive[t.queueName()]--
		}
		needPump = true // 归还槽位 → 唤醒排队任务 (原实现语义)
	}
	m.mu.Unlock()
	if needPump {
		m.pump() // 锁外调用 (pump 自取 m.mu)
	}
}

// pump: 队列里等着的任务, 有槽位就起。
// 出队顺序 = m.order 列表顺序 (列表位置即队列优先级, ▲▼ 上移下移改的就是它)。
func (m *Manager) pump() {
	for {
		m.mu.Lock()
		if len(m.pending) == 0 || m.active >= m.concurrencyLimitLocked() {
			m.mu.Unlock()
			return
		}
		pendingSet := make(map[string]bool, len(m.pending))
		for _, id := range m.pending {
			pendingSet[id] = true
		}
		// 按 order 顺序找第一个"全局与所在队列都有空位"的排队任务
		// (队满的跳过继续找 —— 不让一个满队列堵住其它队列的活)
		id := ""
		for _, oid := range m.order {
			if !pendingSet[oid] {
				continue
			}
			t := m.tasks[oid]
			if t == nil {
				id = oid
				break
			}
			lim := m.queueLimitLocked(t.queueName())
			if lim <= 0 || m.qActiveOf(t.queueName()) < lim {
				id = oid
				break
			}
		}
		if id == "" {
			// v0.25.4: 剩下的排队任务全在已满的自定义队列里 → 收手等
			// releaseSlot 再 pump。旧版兜底取 pending[0] 强行启动, 队列
			// 并发上限形同虚设。
			m.mu.Unlock()
			return
		}
		m.pending = removeID(m.pending, id)
		t := m.tasks[id]
		if t == nil {
			m.mu.Unlock()
			continue
		}
		m.active++
		t.slotHeld = true
		if m.qActive == nil {
			m.qActive = map[string]int{}
		}
		m.qActive[t.queueName()]++
		// v0.30.1: 槽位授予与 running 置位同一临界区 —— 否则 pump 占槽后、
		// launch 前的窗口里 requestStart 读到 running=false 也走 launch,
		// 两代 worker 并存 (槽位错账 + 历史可重复入账)。
		t.mu.Lock()
		t.running = true
		t.mu.Unlock()
		m.mu.Unlock()

		t.mu.Lock()
		if t.removed {
			t.mu.Unlock()
			m.releaseSlot(t)
			continue
		}
		t.queued = false
		t.mu.Unlock()
		t.launch(m, t.pauseSeq.Load()) // v0.35.5: 暂停世代快照
	}
}

// removeID: 从切片里摘掉第一个等于 id 的元素 (保持其余顺序)。
func removeID(ids []string, id string) []string {
	for i, x := range ids {
		if x == id {
			return append(ids[:i], ids[i+1:]...)
		}
	}
	return ids
}

// MoveTask: 调整任务在列表/队列中的位置 (dir: -1 上移 / +1 下移)。
// 只与相邻方向的**排队中**任务交换 —— 下载中/已完成的行不受影响 (IDM 语义:
// 排序只对等待队列生效)。交换后立即 pump: 若新队首有空闲槽位马上开跑。
func (m *Manager) MoveTask(id string, dir int) {
	m.mu.Lock()
	idx := -1
	for i, oid := range m.order {
		if oid == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return
	}
	swap := -1
	if dir < 0 {
		for i := idx - 1; i >= 0; i-- {
			if t := m.tasks[m.order[i]]; t != nil && t.status() == "queued" {
				swap = i
				break
			}
		}
	} else {
		for i := idx + 1; i < len(m.order); i++ {
			if t := m.tasks[m.order[i]]; t != nil && t.status() == "queued" {
				swap = i
				break
			}
		}
	}
	if swap < 0 {
		m.mu.Unlock()
		return
	}
	m.order[idx], m.order[swap] = m.order[swap], m.order[idx]
	m.mu.Unlock()
	m.saveManifestDebounced() // v0.36.0: ▲▼ 连点合并写 (顺序变化崩溃窗口 ≤150ms 无碍)
	m.pump()
}

// PauseAll: 暂停全部下载中/探测中的任务 (托盘/前端「暂停全部」)。
// 探测中的任务一并按住 —— 否则探测定型后又开跑 (v0.25.5)。
func (m *Manager) PauseAll() {
	m.mu.Lock()
	ids := append([]string(nil), m.order...)
	m.mu.Unlock()
	for _, id := range ids {
		if t := m.task(id); t != nil {
			st := t.status()
			if st == "down" || st == "probing" {
				m.Pause(id)
			}
		}
	}
}

// ResumeAll: 继续全部暂停/失败的任务 (排队中的保持排队, 不重复入队)。
func (m *Manager) ResumeAll() {
	m.mu.Lock()
	ids := append([]string(nil), m.order...)
	m.mu.Unlock()
	for _, id := range ids {
		t := m.task(id)
		if t == nil {
			continue
		}
		if st := t.status(); st == "paused" || st == "error" {
			m.Resume(id)
		}
	}
}

// requestStart: 请求启动一个任务 (新建 / 继续)。拿不到槽位就排队。
func (m *Manager) requestStart(t *task) {
	// 有任务 (重新)开始 → 完成后动作重新武装 (上次可能已触发过一次)
	m.afterDoneFired.Store(false)
	t.mu.Lock()
	if t.removed {
		t.mu.Unlock()
		return
	}
	// v0.25.5: 探测未完成时不启动 —— chunks/模式还没定型, 起了 worker 也
	// 是空转 (0 段任务会被 claimChunk 判成"全部完成")。启动由探测收尾的
	// requestStart 统一发起。
	if t.probing {
		t.mu.Unlock()
		return
	}
	// v0.20.0: 定时未到的任务不启动 (巡回负责到点再叫)
	if !t.startAt.IsZero() && t.startAt.After(time.Now()) && t.startedAt.IsZero() {
		t.mu.Unlock()
		return
	}
	if t.running {
		// 上一轮 worker 还没收工 → 记一笔, 由它退出时接上
		t.resumeReq = true
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()

	// 先从排队队列里摘掉自己 (避免排到队后又被手动启动 → 起两轮 worker)
	m.mu.Lock()
	for i, pid := range m.pending {
		if pid == t.id {
			m.pending = append(m.pending[:i], m.pending[i+1:]...)
			break
		}
	}
	m.mu.Unlock()

	if !m.acquireSlot(t) {
		m.mu.Lock()
		found := false
		for _, id := range m.pending {
			if id == t.id {
				found = true
				break
			}
		}
		if !found {
			m.pending = append(m.pending, t.id)
		}
		// v0.34.0: queued/paused 置位与入队必须在同一临界区 —— 旧版解锁后
		// 再拿 t.mu 写, pump 可在间隙出队+launch (running=true), 两个标志
		// 随后落在运行中的任务上 → worker 全退 → queued+paused 且不在
		// pending 的僵尸态 (永远显示排队, 只有手动继续能救)。
		t.mu.Lock()
		t.queued = true
		t.paused = true
		t.mu.Unlock()
		m.mu.Unlock()
		return
	}
	t.launch(m, t.pauseSeq.Load()) // v0.35.5: 暂停世代快照
}

// createTask: 登记任务并启动。policy: 冲突策略 ("" = 设置默认)。
// expectSHA: 预期指纹 (空 = 无比对; 多源 AFD 任务从 /api/files/sha256 拉取)。
// startAt: 定时开始 (v0.20.0; 零值 = 立即, 未来时刻 = scheduled 状态等巡回)。
// validator: 远端文件变更校验串 (v0.25.4; ETag/Last-Modified, 续传比对用)。
func (m *Manager) createTask(name, relPath string, sources []Source, outDir string, conns int, size int64, stream bool, policy, expectSHA string, startAt time.Time, hls []hlsSegment, validator string, deferStart bool) (string, error) {
	// v0.31.0: createTask 串行化 —— 批量导入 8 路并发时, 查重/冲突改名/注册
	// 不在同一临界区, 两个 goroutine 的 os.Stat 都落空会拿到相同 outPath,
	// 交错写坏同一文件。创建是快路径 (探测已全部异步化), 全程互斥无碍。
	m.createMu.Lock()
	defer m.createMu.Unlock()
	if conns < 1 {
		conns = 1
	}
	if conns > MaxConnsPerTask {
		conns = MaxConnsPerTask // v0.25.4: IDM 同款上限, 拒绝 UI 传来的暴力值
	}
	if stream {
		conns = 1 // 单流模式只能一个连接
	}
	outDir = m.resolveOutDir(outDir)
	// v0.23.0 分类归档: 未显式指定目录 (空/默认下载根) 时按扩展名归类
	if outDir == "" || outDir == m.DownloadDir() {
		if sub := m.categoryFor(name); sub != "" {
			outDir = filepath.Join(outDir, sub)
		}
	}
	rel := relPath
	if rel == "" {
		rel = name
	}
	outPath := filepath.Join(outDir, filepath.FromSlash(rel))

	// 磁盘空间预检 (大小已知时): 剩余 < 文件大小 → 直接拒绝
	if size > 0 {
		if free := DiskFree(outDir); free >= 0 && free < size {
			return "", fmt.Errorf("磁盘空间不足: 需要 %s, 目标盘仅剩 %s", humanBytes(size), humanBytes(free))
		}
	}

	// v0.25.5: 重名任务不再一律拒绝 —— IDM 语义是"再加一条", 默认
	// auto-rename 策略下交给 resolveConflict 改名 (否则反复导入同一批
	// 链接时, 之前失败/暂停留下的任务会把整批新任务全部挡在门外,
	// 用户看到的就是"点了下载列表里什么都没有")。只有 overwrite 策略
	// 仍拒绝 —— 覆盖一个正被在跑任务写着的文件 = 两边都坏。
	m.mu.Lock()
	dup := false
	for _, t := range m.tasks {
		if t.name == name && t.outPath == outPath && t.status() != "done" {
			dup = true
			break
		}
	}
	m.mu.Unlock()
	if dup && policy == "overwrite" {
		return "", errors.New("相同任务已在列表中 (如需重下请先移除旧任务)")
	}

	// 冲突处理 (v0.12): 目标文件/断点已存在 → 按策略改名或覆盖。
	// 断点续传 (.afdstate 存在的任务恢复) 不经过这里, 不受影响。
	if policy == "ask" {
		policy = "auto-rename" // ask 只在确认框里落地为显式选择
	}
	outPath, name = m.resolveConflict(outPath, name, policy)
	if outPath == "" {
		// v0.30.3: 重名候选耗尽 → 明确报错 (旧版静默覆盖既有文件)
		return "", fmt.Errorf("无法生成不重名的目标文件: %s 已存在及其全部候选被占用", name)
	}

	chunkSize := m.chunkSize()
	// v0.30.5: 定号在 newTask 之前并撞号递增 —— 旧实现先 newTask 再在注册
	// 循环里改局部 id, 不回写 t.id → 新任务顶着恢复任务的旧 ID 运行
	// (前端全部操作错位 / 清单双 m001 / 排队永远排不到)
	m.mu.Lock()
	id := fmt.Sprintf("m%03d", m.counter.Add(1))
	for m.tasks[id] != nil {
		id = fmt.Sprintf("m%03d", m.counter.Add(1))
	}
	m.mu.Unlock()
	t := m.newTask(id, name, relPath, outPath, conns, sources, size, buildChunks(size, chunkSize))
	t.stream = stream
	t.chunkSize = chunkSize
	t.expectSHA256 = expectSHA // v0.16.0: 预期指纹 (完成时自动比对 ✓/✗)
	t.startAt = startAt        // v0.20.0: 定时开始
	t.validator = validator    // v0.25.4: 续传变更校验串
	if len(hls) > 0 {
		t.hls = hls
		t.chunks = buildHLSChunks(len(hls)) // 段 i → chunks[i] (覆盖 buildChunks 的占位)
		t.size = 0                          // HLS 总大小未知 (按段计)
	}
	// 302 调度目标 → 集群节点显示名 (per_node 里显示 "HK200" 而非裸域名)。
	// 失败 (旧面板/网络抖动) 就是 nil, 按原始 host 显示, 不挡下载。
	for _, s := range sources {
		if s.Kind == "afd" {
			t.nameMap = m.nodeNamesFor(s)
			break
		}
	}
	// 锁定入口节点: 302 指向其它节点时拒跟, 重试直至入口直连。
	// v0.37.0: 加 len 守卫 —— BT 任务 (sources 空) 走本函数不再越界 panic。
	if m.PinEntry() && len(sources) > 0 {
		t.pinHost = sourceHost(sources[0])
	}

	m.mu.Lock()
	m.tasks[id] = t
	m.order = append(m.order, id)
	m.mu.Unlock()
	// v0.36.0: 批量导入 N 条 = N 次全量清单写 → 防抖合并 (IO 放大治理);
	// 新任务另有 t.saveState 断点文件兜底, 150ms 合并窗口崩溃丢失可再建。
	m.saveManifestDebounced()
	t.saveState()
	// v0.30.1: deferStart = 调用方 (startMulti) 要先置 probing 再请求启动。
	// 旧顺序里 requestStart 在 probing 置位前跑, 0 段任务空 launch 一轮
	// (launchedOnce 被污染 → 首次真实启动多付 8s 续传校验 + 重复日志)。
	if !deferStart {
		m.requestStart(t)
	}
	return id, nil
}

// resolveConflict: 目标文件/断点已存在时按策略处理, 返回最终 outPath 与任务名。
//
//	auto-rename (默认): 找 "name (n).ext" 空位 (IDM 默认行为)
//	overwrite:          删旧文件与旧断点, 原名重下
//	ask / 其它:         视同 auto-rename (确认框流程会把选定结果显式传入)
//
// 注意: 正常断点续传 (重启恢复) 走 loadManifest, 不经过这里。
func (m *Manager) resolveConflict(outPath, name, policy string) (string, string) {
	if policy == "" {
		m.mu.Lock()
		policy = m.conflictPolicyLocked()
		m.mu.Unlock()
	}
	exists := func() bool {
		if _, err := os.Stat(outPath); err == nil {
			return true
		}
		if _, err := os.Stat(outPath + stateSuffix); err == nil {
			return true
		}
		return false
	}
	if !exists() {
		return outPath, name
	}
	if policy == "overwrite" {
		_ = os.Remove(outPath)
		_ = os.Remove(outPath + stateSuffix)
		return outPath, name
	}
	// auto-rename: "name (1).ext" 递增找空位
	dir := filepath.Dir(outPath)
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for n := 1; n < 1000; n++ {
		cand := fmt.Sprintf("%s (%d)%s", base, n, ext)
		p := filepath.Join(dir, cand)
		if _, err := os.Stat(p); err != nil {
			if _, err := os.Stat(p + stateSuffix); err != nil {
				return p, cand
			}
		}
	}
	// v0.30.3: 999 个候选全占用 (可脚本构造) → 返回空路径 (调用方报错),
	// 不再回落原名覆盖既有文件 (auto-rename = 永不让开也绝不覆盖)
	return "", name
}

// StartMultiTask: 多源分段下载 —— 一个任务带多个源, 客户端把分段摊给各源并发拉。
//
// 探测阶段决定形态: 所有源都支持 Range → 分段模式; 都不支持 → 单流模式
// (服务器忽略 Range 时硬按分段写会写坏文件)。
func (m *Manager) StartMultiTask(name string, sources []Source, outDir string, conns int) (string, error) {
	return m.startMulti("", name, sources, outDir, conns, "", nil, time.Time{})
}

// startMulti: 真正的多源任务入口 (relPath 非空 = 来自服务器文件库)。
// policy: 冲突策略 ("": 用设置默认; 确认框流程会带显式选择)。
//
// v0.25.5 起任务先行 (IDM 语义: 点下载, 列表立刻有行): 任务以 probing 态
// 同步入列, 源探测 (每源最长 20s, 批量导入下延迟会被放大成分钟级空白)
// 全部挪到后台; 探测定型 (分段/单流/多源取舍、指纹、磁盘复查) 后自动
// 请求启动。批量导入因此秒级出全量条目, 不再有"点了下载列表是空的"。
func (m *Manager) startMulti(relPath, name string, sources []Source, outDir string, conns int, policy string, headers map[string]string, startAt time.Time) (string, error) {
	if len(sources) == 0 {
		return "", errors.New("至少需要一个下载源")
	}
	// v0.20.0 站点认证: 用户自定义头应用到所有直链源 (afd 源自带会话,
	// 不覆盖 —— 显式 headers 只为直链防盗链场景设计)
	for i := range sources {
		if sources[i].Kind != "url" {
			continue
		}
		// v0.23.0 站点认证库: 按 host 匹配自动带 (任务显式 headers 优先覆盖)
		merged := map[string]string{}
		for k, v := range m.siteAuthFor(sources[i].URL) {
			merged[k] = v
		}
		for k, v := range headers {
			merged[k] = v
		}
		if len(merged) > 0 {
			sources[i].Headers = merged
		}
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("任务名不能为空")
	}
	if conns < 1 {
		conns = 1
	}
	// 任务先行: size/模式未知, 以占位形态入列 (probing 态挡住启动)。
	id, err := m.createTask(name, relPath, sources, outDir, conns, 0, false, policy, "", startAt, nil, "", true)
	if err != nil {
		return "", err
	}
	t := m.task(id)
	if t == nil {
		return id, nil
	}
	t.mu.Lock()
	t.probing = true
	t.mu.Unlock()
	// v0.30.1: probing 先置位再请求启动 —— createTask 尾部的 requestStart
	// 提前到 probing 之后 (旧顺序空 launch 一轮 0 段任务)
	m.requestStart(t)
	t.logf("已创建, 正在探测 %d 个源…", len(sources))
	go m.finalizeProbing(t, sources, relPath)
	return id, nil
}

// finalizeProbing: 后台探测定型 —— 探测各源 → 取舍多源/单流 → 回填任务的
// size/分段/校验串/预期指纹 → 磁盘复查 → 解除 probing 并请求启动。
// 探测全失败 = 降级单流 (v0.25.2 语义, 说明写任务日志)。
func (m *Manager) finalizeProbing(t *task, sources []Source, relPath string) {
	type probed struct {
		src     Source
		size    int64
		rangeOK bool
		val     string
	}
	var ok []probed
	var lastErr error
	for _, s := range sources {
		p, err := m.cl.probeSource(context.Background(), s)
		if err != nil {
			lastErr = err
			continue
		}
		ok = append(ok, probed{src: s, size: p.size, rangeOK: p.rangeOK, val: p.validator})
	}
	removed := false
	t.mu.Lock()
	removed = t.removed
	t.mu.Unlock()
	if removed {
		t.mu.Lock()
		t.probing = false
		t.mu.Unlock()
		return
	}
	if len(ok) == 0 {
		// 探测全失败 (慢链路超时/防盗链) → 降级单流 size 未知, 下载期再重试。
		// 保留用户/站点认证头; 原因写任务日志 (不占 errStr —— 那是故障语义)。
		t.mu.Lock()
		t.stream = true
		t.conns = 1
		t.mu.Unlock()
		t.logf("探测失败, 按单流模式下载 (未知大小): %s", errText(lastErr))
		m.finishProbingAndStart(t)
		return
	}
	// 参考大小优先取"探测到真实大小"的源 (首源未知时不再丢掉有真实大小的源);
	// 各源大小必须一致 —— 尺寸不同的源供流会写坏文件, 直接剔除。
	size := int64(0)
	for _, p := range ok {
		if p.size > 0 {
			size = p.size
			break
		}
	}
	var same []probed
	for _, p := range ok {
		if p.size == size {
			same = append(same, p)
		}
	}
	var ranged []probed
	for _, p := range same {
		if p.rangeOK {
			ranged = append(ranged, p)
		}
	}
	// size 未知 (<=0) 强制单流 —— 分段模式靠 buildChunks(size) 切段,
	// size=0 切出 0 个段, 任务建出来瞬间"全部完成" (空文件)。
	stream := len(ranged) == 0 || size <= 0
	final := same
	if !stream {
		final = ranged
	}
	finalSources := make([]Source, 0, len(final))
	for _, p := range final {
		finalSources = append(finalSources, p.src)
	}
	// v0.16.0 预期指纹: 服务端 /api/files/sha256 提供下载根文件指纹, 完成
	// 后自动比对 (✓/✗)。任何失败都静默跳过, 绝不挡下载。
	expectSHA := m.fetchExpectSHA(relPath, finalSources)
	// 变更校验串 (ETag/Last-Modified) 取自首个入选源 —— 续传比对用。
	validator := ""
	if len(final) > 0 {
		validator = final[0].val
	}
	// v0.30.3 真修: PinEntry 拿 m.mu, 必须在 t.mu.Lock 之前快照 ——
	// v0.30.1 只加了注释、调用仍留在 t.mu 临界区内 (锁序反转 ABBA 死锁
	// 实际未修, 本轮审计复查抓出)。任务已入列, 轮询持 m.mu 走到它的
	// t.mu 就与此处互等 = 全 Manager 冻结。
	pinEntry := m.PinEntry()
	t.mu.Lock()
	if stream {
		t.stream = true
		t.conns = 1
		if size > 0 {
			// CL 已知必须回填 —— 单流完成时的"实收 ≠ Content-Length = 短收
			// 判失败"校验全靠它; 丢了它半截文件又会静默标成已完成
			t.size = size
		}
	} else {
		t.size = size
		t.validator = validator
		// v0.35.4: FTP 源强制单连接 —— FTP 是单源协议, 8 个 worker 各发一个
		// REST 请求并发打同一个服务器 (真机实测: 8 连接 × 假服务器只接受
		// 一个数据连接 → 6 次重试耗尽报错)。段模式保留 (每段一个 REST
		// 偏移 → 断点续传能力不丢), 只是不并发。
		for _, s := range t.sources {
			if s.src.Kind == "ftp" {
				t.conns = 1
				break
			}
		}
		// v0.29.1: 大文件自适应大段 (IDM 同款"按连接数分大块")。
		// 实测: 每次 Range 请求服务端有 1~3s 固定开销 (代理建连/首字节),
		// 段越小开销占比越高 —— 2MB 段实测只有 1.4-1.6 MB/s, 16MB 段 18.7
		// MB/s (裸速 20)。仅对 ≥64MB 的大文件生效 (段 = max(用户配置,
		// min(上限, size/连接数))); 小文件段数本来就少, 保持用户配置不动。
		// v0.32.0: 上限 16MB → 64MB —— fetchRange 边拉边写后段不再整段
		// 缓冲 (内存峰值 8×1MB), 大段只剩"请求固定开销占比"一个约束,
		// 64MB 段开销占比趋零; 中断时已拉字节切成完成前缀保留, 大段不再
		// 有"超时全损"风险。v0.34.0: 计算提取为 adaptiveChunkSize 共用。
		t.chunks = buildChunks(size, adaptiveChunkSize(size, t.conns, t.chunkSize))
	}
	// v0.25.5: 按探测结论重建源列表 (剔除大小不一致/不支持 Range 的源) ——
	// 旧版在 createTask 前就过滤, 任务先行后必须在这里补上, 否则不一致的
	// 源照样供流写坏文件。workers 未启动 (probing), 换列表安全。
	states := make([]*sourceState, 0, len(finalSources))
	for _, s := range finalSources {
		states = append(states, &sourceState{src: s, size: size})
	}
	t.sources = states
	// 锁定入口节点按最终首源重算 (原首源可能已被剔除) — 用锁外快照
	if pinEntry && len(finalSources) > 0 {
		t.pinHost = sourceHost(finalSources[0])
	}
	t.expectSHA256 = expectSHA
	t.mu.Unlock()
	// 磁盘复查 (创建时大小未知没查成): 剩余 < 文件大小 → 停在失败态等人工
	if size > 0 {
		if free := DiskFree(filepath.Dir(t.outPath)); free >= 0 && free < size {
			t.mu.Lock()
			t.errStr = fmt.Sprintf("磁盘空间不足: 需要 %s, 目标盘仅剩 %s", humanBytes(size), humanBytes(free))
			t.paused = true
			t.probing = false
			t.mu.Unlock()
			t.logf("探测完成: %s, 磁盘空间不足", humanBytes(size))
			return
		}
	}
	t.logf("探测完成: %s, %d 个可用源, %s", humanBytes(size), len(finalSources),
		map[bool]string{true: "单流模式", false: "分段模式"}[stream])
	// v0.34.0: 探测定型结果回写清单 —— 旧版 Stream/Conns/ChunkSize 停在
	// 创建时的值, 单流任务重启被当成"1 字节分段任务"恢复 (审计 P2)。
	// v0.36.0: 保持**同步** —— 定型落盘是崩溃恢复保证 (v0.35.1 修复的正是
	// "定型后没落盘→崩溃降级单流重下整个文件"), 防抖窗口 = 恢复退化窗口。
	m.saveManifest()
	// v0.35.1: 定型后立刻落一次断点状态 —— 段表与真实大小此前只在**首个段
	// 完成**时才写盘 (saveStateDebounced), 大文件慢速下这个窗口可达十几秒:
	// 期间崩溃 → 状态文件仍是创建时的 {size:0, chunks:[]} → 重启恢复按
	// "大小未知" 降级成**单流** (分段续传信息全丢, 整文件重下)。这里补
	// 一次同步写, 成本一次小文件写盘。
	t.saveState()
	m.finishProbingAndStart(t)
}

// finishProbingAndStart: 解除 probing 并请求启动 —— 探测期间用户按了暂停
// 就不启动 (v0.25.5 修复: 旧路径 launch 会清 paused, 用户按的暂停被探测
// 收尾覆盖, 任务照跑不误)。
func (m *Manager) finishProbingAndStart(t *task) {
	t.mu.Lock()
	paused := t.paused
	t.probing = false
	t.mu.Unlock()
	if !paused {
		m.requestStart(t)
	}
}

// fetchExpectSHA: 按 relPath 向首个 AFD 源所属面板查文件指纹。
// 未登录/旧面板/大文件未缓存 → 返回 "" (跳过比对)。
func (m *Manager) fetchExpectSHA(relPath string, sources []Source) string {
	for _, s := range sources {
		if s.Kind != "afd" {
			continue
		}
		srv := m.serverForSource(s)
		if srv.URL == "" {
			continue // v0.30.3: 这台没会话 → 试下一台 AFD 源 (不再整体放弃)
		}
		var resp struct {
			SHA256 string `json:"sha256"`
		}
		if err := m.cl.panelGetWith(srv, "/api/files/sha256?path="+url.QueryEscape(relPath), &resp); err != nil {
			continue // v0.30.3: 单台瞬时失败 → 试下一台 (全部失败才返回空)
		}
		return resp.SHA256
	}
	return ""
}

// StartURL: 单源直链下载 (游客可用)。
func (m *Manager) StartURL(rawURL, outDir string, conns int) (string, error) {
	return m.StartURLAs(rawURL, "", outDir, conns, "")
}

// URLProbeView: 下载前确认框的探测结果。
type URLProbeView struct {
	Name    string `json:"name"`     // 推断的文件名 (Content-Disposition 优先, 回退 URL)
	Size    int64  `json:"size"`     // 文件总长 (0 = 未知)
	RangeOK bool   `json:"range_ok"` // 支持分段
	Free    int64  `json:"free"`     // 目标盘剩余字节 (-1 未知)
}

// ProbeURL: 下载前确认 —— 先探测文件名/大小/分段能力 (不下载)。
func (m *Manager) ProbeURL(rawURL string) (URLProbeView, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "ftp") {
		return URLProbeView{}, errors.New("仅支持 http(s)/ftp 链接")
	}
	p, err := m.cl.probeSource(context.Background(), Source{URL: rawURL, Kind: "url"})
	if err != nil {
		return URLProbeView{}, err
	}
	name := p.name
	if name == "" {
		name = sanitizeFileName(filepath.Base(u.Path))
	}
	if name == "" || name == "." || name == "/" {
		name = "download.bin"
	}
	return URLProbeView{Name: name, Size: p.size, RangeOK: p.rangeOK, Free: DiskFree(m.DownloadDir())}, nil
}

// StartURLAs: 带显式文件名与冲突策略的单源下载 (确认对话框用)。
// name 为空 → 从 URL 推断; policy 为空 → 用设置默认。
// v0.33.2: m3u8 自动路由 HLS 引擎 (与 StartURLAsAdvanced 同款) —— 旧版只有
// 确认框路径识别, 批量/剪贴板多行路径把播放列表文本当文件下载。
func (m *Manager) StartURLAs(rawURL, name, outDir string, conns int, policy string) (string, error) {
	if isHLSURL(rawURL) {
		return m.StartHLS(rawURL, name, outDir, conns, policy)
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "ftp") {
		return "", errors.New("仅支持 http(s)/ftp 链接")
	}
	// 空名先回退到 URL 推断再统一 sanitize —— sanitizeFileName 对空串自带
	// "download.bin" 兜底, 先 sanitize 会把空名判断短路 (v0.12 首build踩过)
	raw := strings.TrimSpace(name)
	if raw == "" || raw == "." || raw == "/" {
		raw = filepath.Base(u.Path)
	}
	name = sanitizeFileName(raw)
	if name == "" || name == "." || name == ".." {
		name = "download.bin"
	}
	// v0.35.4: FTP 源 (引擎自 v0.24.0 就有完整客户端 —— 此前只有引擎侧
	// 入口, 前端只认 http, 设置页还写着"规划中"; 现在正式对外开放)
	kind := "url"
	if u.Scheme == "ftp" {
		kind = "ftp"
	}
	return m.startMulti("", name, []Source{{URL: rawURL, Label: u.Host, Kind: kind}}, outDir, conns, policy, nil, time.Time{})
}

// BatchResult: 批量导入的单条结果。
type BatchResult struct {
	URL string `json:"url"`
	ID  string `json:"id,omitempty"`
	Err string `json:"err,omitempty"`
}

// StartURLBatch: 批量导入 —— 每条链接各建一个任务 (IDM 的 Import Batch)。
// 与多源合并 (StartMultiTask) 是两回事: 这里的多行 = 多个不同文件。
func (m *Manager) StartURLBatch(urls []string, outDir string, conns int) []BatchResult {
	// v0.25.2: 并发 8 路创建 (旧版串行逐条同步探测, 慢链路下 56 条 =
	// 前端卡 18 分钟无任何任务出现)。结果按入参顺序回填。
	out := make([]BatchResult, len(urls))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, u := range urls {
		u = strings.TrimSpace(u)
		out[i] = BatchResult{URL: u}
		if u == "" {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, u string) {
			defer wg.Done()
			defer func() { <-sem }() // v0.30.1: 工作做完才归还 (旧代码一启动就还, 8 路限流形同虚设)
			r := BatchResult{URL: u}
			id, err := m.StartURL(u, outDir, conns)
			if err != nil {
				r.Err = errText(err)
			} else {
				r.ID = id
			}
			out[i] = r
		}(i, u)
	}
	wg.Wait()
	return out
}

// Start: 已登录服务器上的文件 (下载根相对路径) → 多源任务。
func (m *Manager) Start(name, outDir string, conns int) (string, error) {
	if m.Session().Mode != "cluster" {
		return "", errors.New("未登录服务器")
	}
	rel, err := cleanRelPath(name)
	if err != nil {
		return "", err
	}
	sources, err := m.sourcesForFile(rel)
	if err != nil {
		return "", err
	}
	return m.startMulti(rel, filepath.Base(rel), sources, outDir, conns, "", nil, time.Time{})
}

// BuildMultiSourceTask: 文件库条目 → 多源下载任务 (所有持有该文件的服务器
// 都成为源)。这是"多元下载"的主入口。
func (m *Manager) BuildMultiSourceTask(relPath, outDir string, conns int) (string, error) {
	rel, err := cleanRelPath(relPath)
	if err != nil {
		return "", err
	}
	sources, err := m.sourcesForFile(rel)
	if err != nil {
		return "", err
	}
	return m.startMulti(rel, filepath.Base(rel), sources, outDir, conns, "", nil, time.Time{})
}

// ListFiles: 列出已登录服务器下载根文件 (未登录报错)。
func (m *Manager) ListFiles() ([]FileEntry, error) {
	if m.Session().Mode != "cluster" {
		return nil, errors.New("未登录服务器")
	}
	files, _, err := m.cl.listFiles("")
	if err != nil {
		var he *HTTPError
		if errors.As(err, &he) && he.Code == http.StatusUnauthorized {
			m.markUnauthorized()
		}
	}
	return files, err
}

// ClusterNodes: 集群节点列表 (v0.14.0 起走 /api/cluster/nodes 富字段)。
// 实现移至 engine/cluster.go。

// nodeNamesFor: 面板 /api/cluster/nodes → "302 调度目标 host → 节点显示名"。
//
// 调度 Location 的 host = 成员 gossip tags.tracker_url 去掉 /announce
// (服务端 memberPanelBase); tracker_url 缺失时回落 https://<addr> —
// 两个 host 都映射。5 分钟缓存; 拉取失败返回 nil (调用方按原始 host
// 显示, 不影响下载)。仅对 afd 源有意义。
func (m *Manager) nodeNamesFor(src Source) map[string]string {
	srv := m.serverForSource(src)
	if srv.URL == "" {
		return nil
	}
	m.nodeNameMu.Lock()
	if m.nodeNameCache != nil {
		if e, ok := m.nodeNameCache[srv.URL]; ok && time.Since(e.at) < 5*time.Minute {
			m.nodeNameMu.Unlock()
			return e.names
		}
	}
	m.nodeNameMu.Unlock()

	var nodes []struct {
		Name string `json:"name"`
		Addr string `json:"addr"`
		Tags struct {
			TrackerURL string `json:"tracker_url"`
		} `json:"tags"`
	}
	if err := m.cl.panelGetWith(srv, "/api/cluster/nodes", &nodes); err != nil {
		return nil // 端点不在/旧版面板/未授权 —— 名字解析是纯增益, 不挡下载
	}
	names := make(map[string]string, len(nodes)*2)
	for _, n := range nodes {
		if n.Name == "" {
			continue
		}
		if tu := n.Tags.TrackerURL; tu != "" {
			if u, err := url.Parse(tu); err == nil && u.Host != "" {
				names[u.Host] = n.Name
			}
		}
		if n.Addr != "" {
			names[n.Addr] = n.Name
		}
	}
	if len(names) == 0 {
		return nil
	}
	m.nodeNameMu.Lock()
	if m.nodeNameCache == nil {
		m.nodeNameCache = map[string]*nodeNamesEntry{}
	}
	m.nodeNameCache[srv.URL] = &nodeNamesEntry{names: names, at: time.Now()}
	m.nodeNameMu.Unlock()
	return names
}

// serverForSource: 按源 URL 前缀匹配已登录服务器 (afd 源的 URL 就是
// "服务器地址 + /api/files/download?name=..." 拼出来的)。
func (m *Manager) serverForSource(src Source) Server {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.conf.Servers {
		base := strings.TrimRight(s.URL, "/")
		if s.Cookie == "" && s.Token == "" {
			continue
		}
		if src.URL == s.URL || strings.HasPrefix(src.URL, base+"/") {
			return s
		}
	}
	return Server{}
}

// Pause / Resume / Remove / States -----------------------------------------

func (m *Manager) task(id string) *task {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tasks[id]
}

// CancelTaskSchedule v0.22.0: 取消任务的定时 (startAt 清零)。scheduled 态
// 任务回到 paused 等手动继续; 已在跑/已完成的任务不动。
func (m *Manager) CancelTaskSchedule(id string) error {
	t := m.task(id)
	if t == nil {
		return errors.New("任务不存在")
	}
	t.mu.Lock()
	if t.startedAt.IsZero() {
		t.startAt = time.Time{}
	}
	t.mu.Unlock()
	m.saveManifestDebounced() // v0.36.0: 定时取消非关键, 防抖
	return nil
}

// SetTaskNodeBlocked v0.19.0: 任务级禁用/启用一个供流节点 (host:port)。
// 即时生效 —— 在途段不受影响, 之后的选源/302 跟随立刻按新集合走。
func (m *Manager) SetTaskNodeBlocked(id, host string, blocked bool) error {
	t := m.task(id)
	if t == nil {
		return errors.New("任务不存在")
	}
	if host == "" {
		return errors.New("host 为空")
	}
	t.SetNodeBlocked(host, blocked)
	// v0.36.0: 保持**同步** —— 禁用集合是 v0.19.0 明确的持久化保证
	// (TestV190 钉住"改完即重启也能恢复"), 防抖窗口 = 语义窗口。
	m.saveManifest()
	return nil
}

// Pause: 暂停任务 (worker 退出, 并发槽位归还)。
func (m *Manager) Pause(id string) {
	t := m.task(id)
	if t == nil {
		return
	}
	t.mu.Lock()
	t.paused = true
	t.queued = false
	t.resumeReq = false
	t.pauseSeq.Add(1) // v0.35.5: 窗口暂停守卫世代 +1 (launch 比对快照)
	// v0.34.0: 用户暂停压倒自动重试 —— 旧版不清 retryAt, 失败任务按暂停后
	// 仍会被 retryLoop 到点拉起继续跑流量 (PauseAll 也拦不住 error 态)。
	t.retryAt = time.Time{}
	if t.hlsCond != nil {
		t.hlsCond.Broadcast() // v0.25.4: 唤醒按序写入者退出 (否则挂着等下一段)
	}
	// v0.30.1: 暂停即断流 (IDM 语义) —— 取消全部在途段请求。旧版只置
	// paused 标志, 在途 16MB 请求要跑完才停 (慢链路几十秒的"假暂停流量")。
	cancels := t.fetchCancels
	t.fetchCancels = nil
	t.mu.Unlock()
	for _, c := range cancels {
		c.cancel() // ctx.Canceled → runChunk 走 pausedByUser 分支, 不算失败
	}
	// v0.17.0: 暂停即强制落盘断点状态 —— 防抖尾部定时器可能还没到点,
	// 进程这时退出会丢最后一两个段的进度 (幂等可重下, 但没必要)。
	t.saveState()
	t.logf("已暂停 (已下载 %s)", humanBytes(t.DoneBytes())) // v0.25.0
	m.mu.Lock()
	for i, pid := range m.pending {
		if pid == id {
			m.pending = append(m.pending[:i], m.pending[i+1:]...)
			break
		}
	}
	m.mu.Unlock()
}

// Resume: 继续 (error 态清错重启)。手动介入 → 自动重试计数清零。
func (m *Manager) Resume(id string) {
	t := m.task(id)
	if t == nil {
		return
	}
	t.logf("手动继续") // v0.25.0
	if t.status() == "done" {
		return // 已完成的不再重跑
	}
	t.mu.Lock()
	t.errStr = ""
	t.retryN = 0
	t.retryAt = time.Time{}
	t.startAt = time.Time{} // v0.20.0: 手动继续 = 立即开始 (用户显式 > 定时)
	t.mu.Unlock()
	m.requestStart(t)
}

// Remove: 移除任务与断点状态 (磁盘文件保留)。
func (m *Manager) Remove(id string) {
	m.mu.Lock()
	t := m.tasks[id]
	if t != nil {
		for i, oid := range m.order {
			if oid == id {
				m.order = append(m.order[:i], m.order[i+1:]...)
				break
			}
		}
	}
	m.mu.Unlock()
	if t == nil {
		return
	}
	t.mu.Lock()
	t.removed = true
	t.paused = true
	t.resumeReq = false
	if t.hlsCond != nil {
		t.hlsCond.Broadcast() // v0.25.4: 唤醒写入者 (挂着 cond.Wait 就 wg.Wait 永不归)
	}
	t.mu.Unlock()
	t.cancel()
	t.closeFile() // v0.25.4: 暂停中的任务句柄还开着, 不关 = Windows 下半成品删不掉
	_ = os.Remove(t.outPath + stateSuffix)
	// v0.37.0: BT 任务清 per-task 缓存目录 (piece completion + 下载数据)。
	// worker 若还在退出途中, bolt 句柄未关时删不干净 — btWorker 退出路径
	// 会看到 removed 再试一次。
	if t.bt {
		btCleanupCacheDir(t.outPath)
	}
	m.mu.Lock()
	delete(m.tasks, id)
	// v0.30.1: 顺手清排队残留 (Pause 同款) —— 否则 pump 空转一轮
	m.pending = removeID(m.pending, id)
	m.mu.Unlock()
	m.saveManifest() // 删除必须同步落盘 (防抖窗口崩溃 = 任务复活)
}

// RemoveEx: 移除任务 + 可选删除磁盘文件 (v0.28.0, IDM 的"取消任务"语义)。
//
// 删不删文件由**用户勾选**决定 (前端确认框的「同时删除磁盘上的文件」),
// 引擎只执行 —— done 与未完成一视同仁 (IDM 同款: 取消任务 = 连成品一起删)。
// v0.35.2: 安全默认放在前端 (勾选框默认按任务状态决定: 全为已完成 → 默认
// 不勾), 引擎不越权替用户决定 —— 用户显式勾了就是明确意图。
// deleteFile 由调用方 (前端) 按用户勾选传入, 引擎不解释、不改写。
func (m *Manager) RemoveEx(id string, deleteFile bool) error {
	outPath := ""
	if t := m.task(id); t != nil {
		t.mu.Lock()
		outPath = t.outPath
		t.mu.Unlock()
	}
	m.Remove(id)
	if deleteFile && outPath != "" {
		// v0.30.1: 哈希协程可能还持着文件句柄 (Windows 共享冲突) → 重试
		// 三次; 仍失败把错误带回前端 (不再静默吞掉"删了但文件还在")
		for i := 0; i < 3; i++ {
			err := os.Remove(outPath)
			if err == nil || os.IsNotExist(err) {
				return nil
			}
			time.Sleep(200 * time.Millisecond)
		}
		return fmt.Errorf("文件删除失败 (可能被其它程序占用): %s", outPath)
	}
	return nil
}

// States: 全部任务快照。
// TaskActiveView: 某链接的活动任务查询结果 (剪贴板去重/确认框警示用)。
// ID 供前端"点下载 = 认领正在进行的任务"跳转定位 (v0.28.0)。
type TaskActiveView struct {
	Active bool   `json:"active"`
	Name   string `json:"name"`
	ID     string `json:"id,omitempty"`
}

// ActiveTaskByURL: 在非 done 任务里找同源 URL 的任务 —— 一个链接同时只允许
// 一个进行中任务 (v0.27.0): 剪贴板自动添加/新建对话框/批量提交据此跳过
// 已在下载的链接, 不再重复建出 "xxx (1).zip" 式的副本任务。
func (m *Manager) ActiveTaskByURL(rawURL string) TaskActiveView {
	m.mu.Lock()
	ids := append([]string(nil), m.order...)
	m.mu.Unlock()
	for _, id := range ids {
		t := m.task(id)
		if t == nil {
			continue
		}
		t.mu.Lock()
		found := false
		for _, s := range t.sources {
			if s.src.URL == rawURL {
				found = true
				break
			}
		}
		// v0.37.0: BT 任务无 sources —— 按磁力 URI 匹配 (同磁力同时只允许
		// 一个进行中任务, 与直链同语义)。
		if !found && t.bt && t.magnet != "" && t.magnet == rawURL {
			found = true
		}
		name, tid := t.name, t.id
		t.mu.Unlock()
		if !found {
			continue
		}
		// status() 自己拿 t.mu —— 必须在释放后再调 (Mutex 不可重入)
		// v0.30.1: 活动态收敛 —— error/paused 放行重建 (失败链接重新添加
		// 不再被"已在下载中"挡住并指到一个红色失败任务)
		switch t.status() {
		case "down", "queued", "probing", "scheduled":
			return TaskActiveView{Active: true, Name: name, ID: tid}
		}
	}
	return TaskActiveView{}
}

func (m *Manager) States() []TaskView {
	m.mu.Lock()
	ids := append([]string(nil), m.order...)
	tasks := make([]*task, 0, len(ids))
	for _, id := range ids {
		if t := m.tasks[id]; t != nil {
			tasks = append(tasks, t)
		}
	}
	// 排队位次: 按 order 顺序给 queued 任务编号 (IDM 的队列位置)
	queuePos := map[string]int{}
	{
		n := 0
		for _, oid := range m.order {
			if t, ok := m.tasks[oid]; ok && t.status() == "queued" {
				n++
				queuePos[oid] = n
			}
		}
	}
	m.mu.Unlock()

	now := time.Now()
	out := make([]TaskView, 0, len(tasks))
	for _, t := range tasks {
		st := t.status()
		done := t.doneBytes.Load()
		t.mu.Lock()
		dt := now.Sub(t.lastT).Seconds()
		if dt > 0.2 && st == "down" {
			raw := float64(done-t.lastDone) / dt / (1 << 20)
			if t.speed == 0 {
				t.speed = raw
			} else {
				t.speed = t.speed*0.5 + raw*0.5
			}
			t.lastDone = done
			t.lastT = now
		}
		speed := t.speed
		errStr := t.errStr
		outPath := t.outPath
		created := t.created
		conns := t.conns
		proto := "HTTP 直链"
		shaHex := t.sha256Hex
		hashing := t.hashState == "hashing"
		verify := ""
		if t.expectSHA256 != "" && t.sha256Hex != "" {
			if strings.EqualFold(t.sha256Hex, t.expectSHA256) {
				verify = "ok"
			} else {
				verify = "mismatch"
			}
		}
		// IDM 式信息: 已用秒数 + 平均速度 (下载中)。v0.25.4 起基准是
		// 累计活跃时长 (activeNanos + 本轮已跑时间) —— 旧版用 startedAt
		// 直减, 暂停一晚"已用 3 分钟"会被算成"已用 9 小时"。
		// (此块在大 t.mu 临界区内, running/launchedAt 直接读 —— 这里再
		// Lock 一次 = 自死锁)
		var elapsedSec int64
		var avgSpeed float64
		if st == "down" {
			elapsed := t.activeNanos.Load()
			if t.running && !t.launchedAt.IsZero() {
				elapsed += int64(time.Since(t.launchedAt))
			}
			elapsedSec = elapsed / int64(time.Second)
			if elapsedSec > 0 && done > 0 {
				avgSpeed = float64(done) / float64(elapsed) * 1e9 / (1 << 20)
			}
		}
		qpos := queuePos[t.id]
		var srcList []string
		var srcURLs []string
		// v0.30.1: sources/size 快照在锁内取 (slice 头) —— finalizeProbing/
		// streamWorker 在 t.mu 下整体替换, 锁外读 = 撕裂读
		srcs := t.sources
		tsize := t.size
		for _, s := range srcs {
			lbl := s.src.Label
			if lbl == "" {
				lbl = s.src.URL
			}
			srcList = append(srcList, lbl)
			srcURLs = append(srcURLs, s.src.stripCredentials().URL)
		}
		// 任务标签去协议化 (v0.14.4): 按用户的下载动作命名。
		proto = t.protoLabelLocked()
		var startAtStr string
		if !t.startAt.IsZero() {
			startAtStr = t.startAt.Format("01-02 15:04")
		}
		// v0.35.0: 分段表不再进 States —— 只在详情页用, 由 TaskDetail 按
		// 需拉取 (旧版每 600ms 为每个任务拷全段表 + ≤200 行日志, 任务多时
		// 纯属 GC 燃料)。
		t.mu.Unlock()

		// v0.35.5: 解除 statMu → t.mu 嵌套 (全库唯一的锁序嵌套点, 新增代码
		// 最易踩 ABBA 的地方)。blockedSnapshot 在 t.mu 内取副本, statMu 单锁
		// 遍历 perNode (写侧 statFor 也只持 statMu) —— 两锁从此零嵌套。
		// Blocked 标志可能滞后一个轮询周期 (600ms), 展示语义无碍。
		blockedSnap := t.blockedSnapshot()
		t.statMu.Lock()
		var per []NodeStatView
		for label, s := range t.perNode {
			per = append(per, NodeStatView{Label: label, Host: s.host, Bytes: s.bytes.Load(), Segs: s.segs.Load(), Blocked: s.host != "" && blockedSnap[s.host]})
		}
		t.statMu.Unlock()
		sort.Slice(per, func(i, j int) bool { return per[i].Label < per[j].Label })

		// 各源健康度 (UI 显示"降级中/已停用" + 实测吞吐) — 遍历锁内快照
		var health []SourceHealthView
		for _, s := range srcs {
			lbl := s.src.Label
			if lbl == "" {
				lbl = s.src.URL
			}
			health = append(health, SourceHealthView{
				Label: lbl, Bytes: s.bytes.Load(), Segs: s.segs.Load(),
				Fails: s.fails.Load(), Down: s.down.Load(),
				Speed: float64(s.speed.Load()) / 1e6,
			})
		}

		src := ""
		if len(srcList) > 0 {
			src = srcList[0]
		}
		out = append(out, TaskView{
			ID: t.id, Name: t.name, Proto: proto, Source: src, Path: outPath,
			Created: created.Format("01-02 15:04"), Status: st, Error: errStr,
			Size: tsize, Done: done, Speed: speed, Conns: conns,
			PerNode: per, Sources: srcList, Health: health,
			SHA256: shaHex, Hashing: hashing, Verify: verify, SourceURLs: srcURLs,
			ElapsedSec: elapsedSec, AvgSpeed: avgSpeed, QueuePos: qpos,
			RetryIn: t.retryInSec(),
			StartAt: startAtStr,
			Queue:   t.queueName(),
		})
	}
	return out
}

// StartURLAsAdvanced v0.20.0: 直链任务的完整形态 —— 站点认证请求头
// (每行 "Key: Value") + 定时开始 ("2006-01-02 15:04" 本地时区, 空 = 立即)。
func (m *Manager) StartURLAsAdvanced(rawURL, name, outDir string, conns int, policy, headersText, startAtLocal string) (string, error) {
	if isHLSURL(rawURL) {
		return m.StartHLS(rawURL, name, outDir, conns, policy) // v0.24.0: m3u8 自动走 HLS 引擎
	}
	headers := parseHeaderLines(headersText)
	var startAt time.Time
	if s := strings.TrimSpace(startAtLocal); s != "" {
		parsed, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		if err != nil {
			return "", errors.New("定时格式应为 YYYY-MM-DD HH:MM")
		}
		// 分钟粒度输入: 同一分钟内视为"立即" (避免 now=xx:30:10 → "xx:30" 被判过去)
		if parsed.Before(time.Now().Add(-time.Minute)) {
			return "", errors.New("定时时刻已过去")
		}
		startAt = parsed
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", errors.New("链接无法解析")
	}
	if u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "ftp" {
		return "", errors.New("仅支持 http(s)/ftp 链接")
	}
	raw := strings.TrimSpace(name)
	if raw == "" || raw == "." || raw == "/" {
		raw = filepath.Base(u.Path)
	}
	name = sanitizeFileName(raw)
	if name == "" || name == "." || name == ".." {
		name = "download.bin"
	}
	kind := "url"
	if u.Scheme == "ftp" {
		kind = "ftp" // v0.24.0: FTP 源 (探测走 SIZE, 下载走单流)
	}
	return m.startMulti("", name, []Source{{URL: rawURL, Label: u.Host, Kind: kind}}, outDir, conns, policy, headers, startAt)
}

// ---- v0.23.0 多队列 / 站点库 / 分类 / 重试可配 ------------------------

// AutoRetryMax: 自动重试次数上限 (0 = 关; 零值兼容旧配置 = 3)。
func (m *Manager) AutoRetryMax() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conf.AutoRetryMax == 0 {
		return 3 // 未配置 = 默认 3
	}
	if m.conf.AutoRetryMax < 0 {
		return 0 // -1 = 用户关闭
	}
	return m.conf.AutoRetryMax
}

// queueName: 任务所在队列 (main = 默认主队列)。
func (t *task) queueName() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.queue == "" {
		return "main"
	}
	return t.queue
}

// siteAuthFor: 按 URL host 匹配站点认证库的请求头 (未命中 = nil)。
func (m *Manager) siteAuthFor(rawURL string) map[string]string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, sa := range m.conf.SiteAuths {
		if strings.EqualFold(sa.Host, u.Host) {
			return sa.Headers
		}
	}
	return nil
}

// categoryExtRules: 内置分类规则 (扩展名 → 子目录)。v1 固定规则。
var categoryExtRules = []struct {
	dir  string
	exts map[string]bool
}{
	{"压缩", setOf("zip", "7z", "rar", "gz", "tar", "bz2", "xz")},
	{"视频", setOf("mp4", "mkv", "avi", "mov", "webm", "flv", "wmv", "ts")},
	{"音乐", setOf("mp3", "flac", "wav", "aac", "ogg", "m4a")},
	{"图片", setOf("jpg", "jpeg", "png", "gif", "webp", "bmp")},
	{"文档", setOf("pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx", "txt", "epub")},
	{"程序", setOf("exe", "msi", "apk", "dmg", "iso", "deb", "rpm")},
}

func setOf(keys ...string) map[string]bool {
	m := map[string]bool{}
	for _, k := range keys {
		m[k] = true
	}
	return m
}

// categoryFor: 按任务名扩展名返回归档子目录 (开关关/无匹配 = "")。
func (m *Manager) categoryFor(name string) string {
	m.mu.Lock()
	on := m.conf.AutoCategory
	m.mu.Unlock()
	if !on {
		return ""
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	if ext == "" {
		return ""
	}
	for _, r := range categoryExtRules {
		if r.exts[ext] {
			return r.dir
		}
	}
	return ""
}

// Queues: 队列配置视图 (调度面板)。
func (m *Manager) Queues() []QueueConf {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]QueueConf, len(m.conf.Queues))
	copy(out, m.conf.Queues)
	return out
}

// SetQueueLimit: 设队列并发 (0 = 不限)。main = 全局并发语义。
func (m *Manager) SetQueueLimit(name string, n int) error {
	if name == "" {
		return errors.New("队列名为空")
	}
	m.mu.Lock()
	found := false
	for i := range m.conf.Queues {
		if m.conf.Queues[i].Name == name {
			m.conf.Queues[i].MaxConcurrent = n
			found = true
			break
		}
	}
	if !found {
		m.conf.Queues = append(m.conf.Queues, QueueConf{Name: name, MaxConcurrent: n})
	}
	m.mu.Unlock()
	m.pump() // 队列放宽后排队任务可能能跑
	return m.conf.save()
}

// AddQueue: 新建自定义队列 (重名 = 改并发)。
func (m *Manager) AddQueue(name string, n int) error {
	return m.SetQueueLimit(strings.TrimSpace(name), n)
}

// RemoveQueue: 删除自定义队列 (任务回 main; main 不可删)。
func (m *Manager) RemoveQueue(name string) error {
	if name == "main" || name == "" {
		return errors.New("主队列不可删除")
	}
	m.mu.Lock()
	for i := range m.conf.Queues {
		if m.conf.Queues[i].Name == name {
			m.conf.Queues = append(m.conf.Queues[:i], m.conf.Queues[i+1:]...)
			break
		}
	}
	for _, t := range m.tasks {
		t.mu.Lock()
		if t.queue == name {
			t.queue = "main"
			// v0.34.0: 运行中任务的队列并发账本随迁 (releaseSlot 按当前
			// 队列名扣) —— 旧版不动 qActive, 计数永久错位: 重建同名队列
			// 会被残留计数饿死 (永排不上)。
			if t.running {
				if m.qActive[name] > 0 {
					m.qActive[name]--
				}
				m.qActive["main"]++
			}
		}
		t.mu.Unlock()
	}
	m.mu.Unlock()
	m.pump()
	return m.conf.save()
}

// SetTaskQueue: 把任务移到指定队列 (下次取槽起算; 排队中任务即时重排)。
func (m *Manager) SetTaskQueue(id, queue string) error {
	queue = strings.TrimSpace(queue)
	if queue == "" {
		queue = "main"
	}
	m.mu.Lock()
	ok := queue == "main"
	for _, q := range m.conf.Queues {
		if q.Name == queue {
			ok = true
			break
		}
	}
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("队列 %q 不存在", queue)
	}
	t := m.tasks[id]
	if t == nil {
		m.mu.Unlock()
		return errors.New("任务不存在")
	}
	t.mu.Lock()
	running := t.running
	old := t.queue
	t.queue = queue
	t.mu.Unlock()
	// v0.34.0: 运行中任务的队列并发账本随迁 (同 RemoveQueue)
	if running && old != queue {
		if m.qActive[old] > 0 {
			m.qActive[old]--
		}
		m.qActive[queue]++
	}
	m.mu.Unlock()
	m.saveManifestDebounced() // v0.36.0: 换队列非关键, 防抖
	m.pump() // 排队中的任务立即按新队列重排
	return nil
}

// ---- 站点认证库 ----

// SiteAuths: 站点认证库视图。
func (m *Manager) SiteAuths() []SiteAuth {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]SiteAuth, len(m.conf.SiteAuths))
	copy(out, m.conf.SiteAuths)
	return out
}

// SetSiteAuth: 添加/更新一个站点的认证头 (headersText 每行 Key: Value)。
func (m *Manager) SetSiteAuth(host, headersText string) error {
	host = strings.TrimSpace(host)
	if host == "" {
		return errors.New("host 为空")
	}
	h := parseHeaderLines(headersText)
	if len(h) == 0 {
		return errors.New("请求头为空 (每行 Key: Value)")
	}
	m.mu.Lock()
	replaced := false
	for i := range m.conf.SiteAuths {
		if strings.EqualFold(m.conf.SiteAuths[i].Host, host) {
			m.conf.SiteAuths[i].Headers = h
			replaced = true
			break
		}
	}
	if !replaced {
		m.conf.SiteAuths = append(m.conf.SiteAuths, SiteAuth{Host: host, Headers: h})
	}
	m.mu.Unlock()
	return m.conf.save()
}

// RemoveSiteAuth: 删除一个站点的认证。
func (m *Manager) RemoveSiteAuth(host string) error {
	m.mu.Lock()
	for i := range m.conf.SiteAuths {
		if strings.EqualFold(m.conf.SiteAuths[i].Host, host) {
			m.conf.SiteAuths = append(m.conf.SiteAuths[:i], m.conf.SiteAuths[i+1:]...)
			m.mu.Unlock()
			return m.conf.save()
		}
	}
	m.mu.Unlock()
	return errors.New("站点不存在")
}

// SetAutoCategory: 分类归档开关。
func (m *Manager) SetAutoCategory(on bool) error {
	m.mu.Lock()
	m.conf.AutoCategory = on
	m.mu.Unlock()
	return m.conf.save()
}

// ProxyURL: 当前代理设置 (设置页回显)。
func (m *Manager) ProxyURL() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conf.ProxyURL
}

// SetProxyURL: 代理设置 (空=环境变量 / direct=直连 / http(s)|socks5://...)。
// 保存后**重启生效** (transport 在进程启动时构建, 运行中热换有并发写风险)。
func (m *Manager) SetProxyURL(u string) error {
	u = strings.TrimSpace(u)
	if u != "" && u != "direct" {
		parsed, err := url.Parse(u)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https" && parsed.Scheme != "socks5") {
			return errors.New("格式: http(s)://host:port 或 socks5://host:port, 或 direct")
		}
	}
	m.mu.Lock()
	m.conf.ProxyURL = u
	m.mu.Unlock()
	m.applyProxy()
	return m.conf.save()
}

// applyProxy: 按 conf.ProxyURL 更新全局代理函数 (新建 transport 时读取;
// 已在飞的连接不动 —— 进程重启后 transport 全量重建, 彻底生效)。
func (m *Manager) applyProxy() {
	m.mu.Lock()
	u := m.conf.ProxyURL
	m.mu.Unlock()
	switch {
	case u == "":
		proxyFuncVar = func() func(*http.Request) (*url.URL, error) { return http.ProxyFromEnvironment }
	case u == "direct":
		proxyFuncVar = func() func(*http.Request) (*url.URL, error) { return nil }
	default:
		if pu, err := url.Parse(u); err == nil {
			proxyFuncVar = func() func(*http.Request) (*url.URL, error) { return http.ProxyURL(pu) }
		}
	}
}

// ---- v0.23.0 任务导入/导出 ---------------------------------------------

// ExportTasks: 导出未完成任务清单 (manifestEntry JSON) 到用户选择的文件。
// ExportTasksTo: 导出未完成任务清单到指定文件 (manifestEntry JSON)。
func (m *Manager) ExportTasksTo(path string) error {
	m.manifestMu.Lock()
	raw, err := os.ReadFile(m.manifestPath)
	m.manifestMu.Unlock()
	if err != nil {
		return fmt.Errorf("读取任务清单: %w", err)
	}
	return os.WriteFile(path, raw, 0o644)
}

// outDirAllowed: 导入清单的 OutDir 是否允许 (必须落在下载目录内)。
// 空 = 用当前下载目录 (允许); 相对路径按下载根解析 (不会越界); 绝对路径
// 必须在下载根之内。任务自己选的保存位置可以在下载根之外, 但那是本客户端
// 自己写的清单 —— 校验只针对**外部导入**这一入口。
func (m *Manager) outDirAllowed(outDir string) bool {
	outDir = strings.TrimSpace(outDir)
	if outDir == "" {
		return true
	}
	if !filepath.IsAbs(outDir) {
		return true
	}
	dlRoot, err := filepath.Abs(m.DownloadDir())
	if err != nil {
		return false
	}
	abs, err := filepath.Abs(outDir)
	if err != nil {
		return false
	}
	if strings.EqualFold(abs, dlRoot) {
		return true
	}
	return strings.HasPrefix(strings.ToLower(abs), strings.ToLower(dlRoot)+string(filepath.Separator))
}

// ImportTasksFrom: 从文件导入任务清单 (合并; 同 ID 跳过)。返回导入条数。
// 导入的任务经 loadManifest 恢复为暂停态, 用户手动继续。
func (m *Manager) ImportTasksFrom(path string) (int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	var entries []manifestEntry
	if json.Unmarshal(raw, &entries) != nil {
		return 0, errors.New("文件不是有效的任务清单 (期望 manifestEntry 数组)")
	}
	n := 0
	for _, e := range entries {
		if e.ID == "" || len(e.Sources) == 0 {
			continue
		}
		// v0.35.0: 导入是**外部数据入口** —— OutDir 必须落在下载目录内
		// (旧版只挡 rel, 清单里的绝对 OutDir 照单全收, 恢复后的任务往
		// 下载目录外写文件)。合法恢复路径不受影响: 任务自己选过保存位置
		// 时 OutDir 可以在下载根外, 但那是本客户端自己写的清单。
		if !m.outDirAllowed(e.OutDir) {
			continue
		}
		m.manifestMu.Lock()
		existing, _ := os.ReadFile(m.manifestPath)
		var cur []manifestEntry
		// v0.33.2: 现有清单损坏 (半截 JSON) → 取消导入而非静默覆盖 ——
		// 旧版 cur 保持 nil, 写回时把既有可续传任务条目全部清掉。
		if len(existing) > 0 && json.Unmarshal(existing, &cur) != nil {
			m.manifestMu.Unlock()
			return 0, errors.New("现有任务清单读取失败 (文件损坏), 已取消导入以保护既有任务")
		}
		dup := false
		for _, c := range cur {
			if c.ID == e.ID {
				dup = true
				break
			}
		}
		if !dup {
			cur = append(cur, e)
			// v0.35.5: 写盘失败如实报错并停止导入 —— 旧版忽略错误照常 n++,
			// 导入计数虚高 (界面上"导入 8 条"实际落盘 3 条)。
			b, merr := json.MarshalIndent(cur, "", "  ")
			if merr != nil {
				m.manifestMu.Unlock()
				return n, fmt.Errorf("任务清单序列化失败: %v", errText(merr))
			}
			if werr := writeFileAtomic(m.manifestPath, b); werr != nil {
				m.manifestMu.Unlock()
				return n, fmt.Errorf("任务清单写入失败 (已导入 %d 条): %v", n, errText(werr))
			}
			n++
		}
		m.manifestMu.Unlock()
	}
	if n > 0 {
		m.loadManifest()
	}
	return n, nil
}

// SetAutoRetryMax: 自动重试次数上限 (0 = 关 → 存 -1; 1-20 生效)。
func (m *Manager) SetAutoRetryMax(n int) error {
	if n <= 0 {
		n = -1
	}
	if n > 20 {
		n = 20
	}
	m.mu.Lock()
	m.conf.AutoRetryMax = n
	m.mu.Unlock()
	return m.conf.save()
}

// StartHLS v0.24.0: m3u8 任务入口 —— 解析播放列表 (多码率自动选最高),
// 每段一个并发单元按序拼接; 不支持 live 流。
func (m *Manager) StartHLS(rawURL, name, outDir string, conns int, policy string) (string, error) {
	u := strings.TrimSpace(rawURL)
	cl := m.cl
	pl, err := cl.fetchHLSPlaylist(u)
	if err != nil {
		return "", fmt.Errorf("HLS 解析失败: %w", err)
	}
	if name == "" {
		name = hlsNameFrom(u)
	}
	return m.createTask(name, "", []Source{{URL: u, Label: sourceHostOf(u), Kind: "url"}}, outDir, conns, 0, false, policy, "", time.Time{}, pl.Segments, "", false)
}

// hlsNameFrom: 从 URL/主列表推断输出名 (.ts 容器)。
func hlsNameFrom(u string) string {
	base := filepath.Base(u)
	if i := strings.IndexAny(base, "?#"); i >= 0 {
		base = base[:i]
	}
	base = strings.TrimSuffix(base, ".m3u8")
	if base == "" || base == "." || base == "/" {
		base = "stream"
	}
	return sanitizeFileName(base) + ".ts"
}

// ---- v0.25.0 站点抓取 / ZIP 预览 ----

// ScrapePage v0.25.0: 站点抓取 —— 抓网页并提取全部链接 (批量导入用)。
func (m *Manager) ScrapePage(pageURL string) ([]string, error) {
	return m.cl.scrapePageLinks(strings.TrimSpace(pageURL))
}

// ZipEntry v0.25.0: zip 条目预览。
type ZipEntry struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// ZipPreview v0.25.0: 已完成 zip 任务的条目预览 (archive/zip 读中央目录)。
func (m *Manager) ZipPreview(path string) ([]ZipEntry, error) {
	if !strings.EqualFold(filepath.Ext(path), ".zip") {
		return nil, errors.New("不是 zip 文件")
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out := make([]ZipEntry, 0, len(zr.File))
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		out = append(out, ZipEntry{Name: f.Name, Size: int64(f.UncompressedSize64)})
	}
	return out, nil
}
