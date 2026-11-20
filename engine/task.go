package engine

// task.go — 下载任务: 分段调度 / 多源供流 / 断点状态。
//
// 两种执行形态:
//   - 分段模式 (默认): 文件切成分段, 每个分段独立选源抓取。并发度 = conns。
//   - 单流模式 (stream): 服务器忽略 Range 时启用 —— 一个连接从头拉到尾,
//     边下边写。没有断点续传 (服务器不支持 Range 就没有续传的前提)。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// ChunkSize: 默认分段大小 8MB。
	ChunkSize = int64(8 << 20)
	// MaxChunkRetry: 单个源连续失败多少次后停用该源。
	MaxChunkRetry = 6
	// minSplitSize: 分段再小于此值就不再拆 (否则会碎成上千段)。
	minSplitSize = int64(256 << 10)
	// maxChunks: 分段总数上限 (自适应拆分会增加段数, 得有个闸)。
	maxChunks   = 4096
	stateSuffix = ".afdstate.json"
	// minDiskFree: 磁盘剩余空间预留线 (v0.36.0 中途预检) —— 低于此值任务
	// 提前报错, 不再等写满盘后 O_TRUNC/写失败把半成品搞坏。
	minDiskFree = int64(256 << 20)
	// MaxConnsPerTask v0.25.4: 单任务连接数上限 (IDM 默认 8, 上限 24/32 ——
	// 旧版无钳制, UI 传多大就开多少 worker, 打服务器没商量)。
	MaxConnsPerTask = 32
)

// 节奏注入点 (包级原子变量, 纳秒存整; 测试可改小, 生产代码只读):
//
//	chunkRetryBackoff — runChunk 内部"所有源试过一轮"的退避基数 (乘 attempt+1)
//	retryTick         — 自动重试巡回 tick
//	chunkRetryGap     — 段失败间的固定间隔
//
// v0.33.0 裸变量 → 原子: 测试的 speedup() 改写与上一轮测试泄漏的
// retryLoop/worker goroutine 的读取构成数据竞争, race 检测器全量必炸。
var (
	chunkRetryBackoff atomic.Int64 // 默认 1s
	retryTick         atomic.Int64 // 默认 5s
	chunkRetryGap     atomic.Int64 // 默认 200ms
)

func init() {
	chunkRetryBackoff.Store(int64(time.Second))
	retryTick.Store(int64(5 * time.Second))
	chunkRetryGap.Store(int64(200 * time.Millisecond))
}

// Source: 任务的一个下载源。
//
// 多源下载器模型: 一个任务带多个源, 客户端把分段摊给各源并发拉。
//   - Kind="url": 普通 HTTP 直链 (游客可用)
//   - Kind="afd": 某台已登录 AFD 服务器的文件直链 (带该服务器会话凭证)
type Source struct {
	URL     string            `json:"url"`
	Label   string            `json:"label"`             // 展示名: "SZ" / "HK" / 域名 / "外部"
	Cookie  string            `json:"cookie"`            // afd 源: afd_session cookie
	Token   string            `json:"token"`             // afd 源: Bearer 兜底
	Kind    string            `json:"kind"`              // url | afd
	Headers map[string]string `json:"headers,omitempty"` // v0.20.0 站点认证: 用户自定义请求头
	// (Referer/User-Agent/Cookie/Authorization 等; 显式 UA 覆盖默认 UA)
}

// stripCredentials: 去掉凭证 —— 落盘用 (清单里不存 cookie/token,
// 恢复任务时按服务器地址重新挂)。
func (s Source) stripCredentials() Source {
	s.Cookie = ""
	s.Token = ""
	return s
}

// sourceState: 单源的运行时状态。
type sourceState struct {
	src     Source
	size    int64 // 探测到的文件总长 (0 = 未知)
	bytes   atomic.Int64
	segs    atomic.Int64
	fails   atomic.Int64 // 连续失败次数
	down    atomic.Bool  // 连续失败超限 → 暂停使用
	rrIndex atomic.Int64 // round-robin 游标
	speed   atomic.Int64 // 吞吐 EWMA (B/s, 原子整型存原值; 0 = 未知)
}

// nodeStat: 单来源供流统计。
type nodeStat struct {
	bytes atomic.Int64
	segs  atomic.Int64
	host  string // 节点 host:port (v0.19.0: 详情页禁用按钮的数据源; 空 = 旧账)
}

// chunk: 一个分段。
type chunk struct {
	start, end int64
	done       bool
	busy       bool
	by         string
}

// task: 一个下载任务。
type task struct {
	id      string
	name    string
	relPath string // 相对下载根的路径 (afd 源才有; 直链为空)
	outPath string
	conns   int
	sources []*sourceState
	size    int64
	created time.Time

	// startedAt: 首次开始下载的时刻 (继续/恢复不重置) —— "已用时间"与平均速度的基准。
	startedAt time.Time

	// launchedOnce: 该任务是否跑过至少一轮 (v0.25.4 续传校验的开关)。
	// 新建任务首轮跳过 (startMulti 刚探测过); 之后的每次 launch (暂停后继续 /
	// 失败自动重试 / 重启恢复) 都先对远端做一次"文件是否变更"校验 —— IDM
	// 断点续传的核心安全网: 服务器上的文件换了, 按旧偏移续写就是拼凑出
	// 一个损坏文件。manifest 恢复的任务直接置 true (重启前跑过)。
	launchedOnce bool

	// probing v0.25.5 (t.mu 保护): 任务已入列但源探测还在后台跑 —— v0.25.5
	// 起 startMulti "任务先行" (IDM 语义: 点下载列表立刻有行), 探测在后台
	// 完成后定型 (分段/单流/多源取舍) 并自动启动。探测期间 requestStart
	// 拒绝启动 (chunks 还没定形, 起了 worker 也是空转)。
	probing bool

	// launchedAt / activeNanos (t.mu / 原子): 本轮启动时刻与累计活跃下载时长。
	// IDM 的"已用时间"只计下载中的时间 —— 旧版用 startedAt 直减, 挂起一晚
	// 暂停会把"已用 3 分钟"算成"已用 9 小时"、平均速度被稀释到不可读。
	launchedAt  time.Time
	activeNanos atomic.Int64

	// finished (原子): 完成收尾 (断点清理/哈希起算/清单摘除/历史入账) 已
	// 跑完 —— v0.25.4 收尾统一到 finisher 单点后, "done" 状态只代表字节
	// 齐了, 收尾产物要等这个标志 (测试与关机判定用)。
	finished atomic.Bool

	// validator (t.mu 保护): 远端文件变更校验串 (ETag 优先, 回退 Last-Modified)。
	// 探测/分段抓取响应里取到后存断点状态; 续传校验时两侧都有且不等 →
	// 服务器文件已变更, 断点作废重下。空 = 服务器不给, 只能按大小判。
	validator string

	mu        sync.Mutex
	chunks    []chunk
	paused    bool
	queued    bool
	errStr    string
	speed     float64
	lastDone  int64
	lastT     time.Time
	gen       int // worker 代次 —— 暂停/继续时 +1, 老 worker 自行退出
	running   bool
	removed   bool
	resumeReq bool // 暂停后用户点了继续 → 上一轮 worker 退出时接上
	stream    bool
	chunkSize int64

	slotHeld bool // 占用着并发槽位 (由 Manager.mu 保护)

	// nameMap: 302 调度目标 host → 集群节点显示名 (如 "afd.ll264a.xyz" →
	// "HK200"), 来自面板 /api/cluster/nodes。nil = 没取到, 按原始 host 显示。
	nameMap map[string]string

	// 自动重试 (v0.17.0, t.mu 保护): 任务级失败 (分段/单流重试耗尽) 后按
	// 退避表自动重启, 挂机下大文件不用人工守着。retryN = 已连续自动重试
	// 次数 (手动点继续清零); retryAt 零值 = 没有排程。不持久化 —— 重启后
	// 重新计数 (恢复任务本来就是暂停态, 首次失败再进退避)。
	retryN  int
	retryAt time.Time

	// logLines v0.25.0 (logMu 保护): 任务事件日志环形缓冲 (200 条) —
	// 开始/暂停/失败/重试/源降级/完成全时间线, 详情页「日志」页签展示。
	logMu    sync.Mutex
	logLines []string
	// queue v0.23.0 (t.mu 保护): 任务所在队列 (main = 默认主队列)。
	queue string

	// HLS (v0.24.0, t.mu 保护): m3u8 任务的分段与按序写入状态。
	// hls 段复用 chunks 记账 (chunks[i] 对应段 i, start=段索引);
	// done 在**写入时**置位 (乱序下载窗口内崩溃 → 恢复重下未写段, 幂等)。
	hls     []hlsSegment
	hlsBuf  map[int][]byte // 下载完待按序写入的段 (窗口内)
	hlsSeq  int            // 下一个待写入段
	hlsDone int64          // 已写入字节数
	hlsCond *sync.Cond     // 唤醒写入者 (与 t.mu 关联)
	// hlsResume (t.mu 保护): v0.34.0 跨重启恢复的 HLS 任务 —— 段表待
	// rebuildHLS 重拉播放列表重建, 重建成功前绝不走普通分段路径。
	hlsResume bool

	// startAt v0.20.0 (t.mu 保护): 定时开始时刻。未来 = scheduled 状态,
	// 巡回到点自动启动; 手动「继续」= 立即开始 (清零)。
	startAt time.Time

	// BT/磁力任务 (v0.37.0, t.mu 保护; 见 bt.go): bt=true = BT 任务 —
	// 无 sources (不走限速桶/多源/续传校验), 单 worker (btWorker) 经共享
	// anacrolix client 下载, conns 仅作展示。magnet = 磁力 URI (清单持久化,
	// 恢复/续传重加)。done 判定 = 占位段 allDone (status 的 t.bt 分支)。
	bt     bool
	magnet string

	// blocked v0.19.0 (t.mu 保护): 任务级禁用的节点 host 集合 ("host:port")。
	// 语义: 不从这些节点拿一个字节 —— 302 指过去立刻拒跟重连入口, 入口源
	// 自身被禁则选源跳过。用户在详情页看到某节点正忙时手动排除 (区别于
	// 吞吐自适应避让的自动降级)。持久化在 manifest (BlockedHosts)。
	blocked map[string]bool

	// f: 复用的落盘句柄 (v0.17.0, t.mu 保护) —— 旧版每段 Open/WriteAt/Close,
	// Windows 上 Defender 会 hook 句柄关闭, 段密集时有感。worker 池收尾
	// (launch 的 wg.Wait 后) 与 Remove 时关闭, 暂停期间保持打开 (共享读,
	// 不影响用户预览半成品)。
	f *os.File

	// pinHost: 非空 = 锁定入口节点 (设置「锁定入口节点」开启) —— 302 指向
	// 其它节点时立刻放弃该响应并重试 (不计源失败)。空 = 正常跟随调度。
	pinHost string

	// probeTick: 选源探测游标 —— 每 32 次选源放行一次慢源, 防止速度恢复
	// 后永远喂不到段 (饿死)。
	probeTick atomic.Int64

	// SHA-256 完整性校验 (下载完成后后台计算, 以下字段由 t.mu 保护):
	//   hashState "" | "hashing" | "done" | "failed"
	//   sha256Hex 完成后的十六进制指纹
	//   expectSHA256 预期指纹 (非空时自动比对) —— v0.16.0 起由 fetchExpectSHA
	//   从 AFD 面板 /api/files/sha256 静默获取, 探测期回填; 面板无此端点或
	//   非 afd 源时为空, 只记录哈希供人工比对 (IDM 的"校验"同样依赖外部
	//   指纹来源)。
	hashState    string
	sha256Hex    string
	expectSHA256 string

	// 冷启动侦察门 (v0.8.8): 任何 host 都还没有实测吞吐时, 只放一个
	// worker 出门抓段 —— 它带回的样本 (成功或失败) 喂给自适应避让;
	// 其余 worker 在门前等, 防止首波并发分段被服务端轮询整批指进
	// 未知 (可能极慢) 的节点。侦察样本"无效" (数据来自其它节点) 时
	// 换人再来, 门不开。
	reconDone  atomic.Bool
	reconClaim atomic.Int64
	reconGate  chan struct{}

	doneBytes atomic.Int64
	perNode   map[string]*nodeStat
	statMu    sync.Mutex
	saveMu    sync.Mutex // 串行化断点状态文件的写入 (见 saveState)

	// 断点状态防抖 (v0.17.0, saveMu 保护): 每段落盘成功不再全量写 JSON ——
	// 500ms 内合并, 尾部定时器兜底; 强制点 (暂停/失败/完成/移除) 仍同步写。
	// 崩溃窗口从 0 变 ≤500ms, 代价是 resume 可能重下最后一两个段 (幂等)。
	lastStateSave atomic.Int64 // unix nano
	stateTimer    *time.Timer
	// stateGone (t.mu): 完成清理已删除状态文件 —— 防抖尾部 timer 与删除
	// 竞态时, 写回检查此标志 + all-done, 避免重建孤儿状态文件。
	stateGone bool

	// restoredDone (t.mu): v0.30.1 清单恢复的 done 任务 —— HLS/0 字节任务
	// 的 done 判定 (size>0 && done>=size) 对 size=0 不成立, 用显式标志兜底。
	restoredDone bool

	// fetchCancels (t.mu): 在途段请求的 cancel 注册表 —— Pause 时统一取消,
	// 实现 IDM 的"暂停即断流" (v0.29.1 大段后一个 16MB 在途请求能多跑几十秒)。
	fetchCancels []*pauseHandle

	// pauseSeq (atomic): v0.35.5 窗口暂停守卫的世代计数 —— 每次 Pause 递增。
	// 槽位授予方 (pump/requestStart/finisher 接力) 在调 launch 前快照,
	// launch 临界区比对: 不一致 = 授予→launch 之间用户按了暂停 (HLS 重建
	// 拉播放列表最长 20s), 不复活起跑。区分"用户暂停"与"队列停车标记"
	// (acquireSlot 满时置 paused=true 入 pending, 不递增本计数)。
	pauseSeq atomic.Int64
	// hlsWorkers (atomic): 存活的 HLS 抓取 worker 数 —— 写入者据此判断
	// "还没到货是因为在飞" 还是 "worker 全死光 (失败) 该收尾了"。
	hlsWorkers atomic.Int64

	ctx    context.Context
	cancel context.CancelFunc
}

// pauseHandle: 在途 fetch 的取消句柄 (指针身份用于注销)。
type pauseHandle struct{ cancel context.CancelFunc }


// awaitRecon: 冷启动侦察门。返回 true = 我是侦察兵 (放行); false = 侦察
// 已完成/超时/取消, 直接按避让规则走。
func (t *task) awaitRecon() bool {
	if t.reconDone.Load() {
		return false
	}
	if t.reconClaim.CompareAndSwap(0, 1) {
		return true
	}
	select {
	case <-t.reconGate:
	case <-time.After(15 * time.Second): // 兜底: 侦察兵卡死也不拖垮任务
	case <-t.ctx.Done():
	}
	return false
}

// endRecon: 一次抓取结束后的侦察结算。amScout = 我是侦察兵;
// informative = 本次数据来自入口自身 (能当吞吐基线用)。
// 有效样本 → 开门; 无效 (数据被 302 指去了别的节点) → 换个侦察兵再来。
func (t *task) endRecon(amScout, informative bool) {
	if !amScout {
		return
	}
	if informative {
		if !t.reconDone.Swap(true) {
			close(t.reconGate)
		}
		return
	}
	t.reconClaim.Store(0)
}

// stale: 本 worker 是否已被新一轮取代 (继续/移除)。
func (t *task) stale(gen int) bool {
	if t.ctx.Err() != nil {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.removed || t.gen != gen
}

// claimChunk: 领一个未完成且未被占用的分段。
// 第二个返回值 = 全部完成 (调用方据此收工)。
func (t *task) claimChunk() (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range t.chunks {
		if !t.chunks[i].done && !t.chunks[i].busy {
			t.chunks[i].busy = true
			return i, false
		}
	}
	for i := range t.chunks {
		if !t.chunks[i].done {
			return -1, false
		}
	}
	return -1, true
}

// releaseChunk: 归还一个已占用的分段 (worker 异常退出路径用; 正常成功/
// 失败路径各有自己的清账)。idx 越界 (分段被并发重构过) 时静默忽略。
func (t *task) releaseChunk(idx int) {
	t.mu.Lock()
	if idx >= 0 && idx < len(t.chunks) {
		t.chunks[idx].busy = false
	}
	t.mu.Unlock()
}

// pickSource: 选一个可用源 —— 轮转起手, 已提供字节最少优先。
//
// v0.8.7 起吞吐感知: 实测速度低于最快源 1/10 的源跳过 (每 32 次选源放行
// 一个探测段防饿死)。旧的纯"字节均分"在快慢悬殊时是灾难 —— 慢源永远
// 追不上, 均衡器就一直把段喂给它 (实测 HK 跨境 0.4MB/s vs SZ 25MB/s,
// 任务被拖到 0.21MB/s, 快源反而闲着)。
//
// 连续失败超限的源跳过; 若所有源都被停用则复位一轮 (可能只是网络抖动),
// 否则任务会永久卡在"所有源均不可用"。
func (t *task) pickSource(start int64) *sourceState {
	if len(t.sources) == 0 {
		return nil
	}
	allDown := true
	for _, s := range t.sources {
		if !s.down.Load() {
			allDown = false
			break
		}
	}
	if allDown {
		for _, s := range t.sources {
			s.down.Store(false)
			s.fails.Store(0)
		}
	}
	// 当前最快源的吞吐 (0 = 还没有实测数据 → 不做慢源剔除)
	var fastest int64
	for _, s := range t.sources {
		if v := s.speed.Load(); v > fastest {
			fastest = v
		}
	}
	allowSlow := fastest == 0 || t.probeTick.Add(1)%32 == 0
	best := (*sourceState)(nil)
	base := t.sources[0].rrIndex.Add(1) - 1
	for i := 0; i < len(t.sources); i++ {
		s := t.sources[(int(base)+i)%len(t.sources)]
		if s.down.Load() {
			continue
		}
		if t.isBlocked(sourceHost(s.src)) {
			continue // v0.19.0: 任务级禁用的入口源跳过
		}
		if s.size > 0 && start >= s.size {
			continue // 该源的文件比任务小, 供不了这一段
		}
		if v := s.speed.Load(); !allowSlow && (v == 0 || v*10 < fastest) {
			// 实测远慢于最快源 → 剔除; 速度未知 (首段还没跑完) → 同样等探测
			// 份额, 否则冷启动窗口会把段堆到还没验过速的源上 (实测: 首样本
			// 前的 3s 里, 均衡器把 4 个段全堆给了 0.33MB/s 的慢源)。
			continue
		}
		if best == nil || s.bytes.Load() < best.bytes.Load() {
			best = s
		}
	}
	// 全被慢源规则剔除 → 放宽 (总得有人干活); 任务级禁用不参与放宽 ——
	// 用户显式排除的节点, 宁可报错也不硬吃。
	if best == nil {
		for i := 0; i < len(t.sources); i++ {
			s := t.sources[(int(base)+i)%len(t.sources)]
			if s.down.Load() || t.isBlocked(sourceHost(s.src)) || (s.size > 0 && start >= s.size) {
				continue
			}
			if best == nil || s.bytes.Load() < best.bytes.Load() {
				best = s
			}
		}
	}
	return best
}

// sourceHost: 源 URL 的 host (含端口), 用于识别"响应来自源本身还是
// 302 调度指去的其他节点"。
func sourceHost(src Source) string {
	u, err := url.Parse(src.URL)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Host
}

// servingLabel: 分段记账标签 —— 按**实际供数节点**归属。
//
// 面板 302 调度 (v3.19.77 mini-CDN) 会把部分连接轮询指到集群其他节点;
// fetchRange/streamSource 返回的 host 是跟随重定向后的最终 host。
// finalHost 与源自身 host 一致 → 数据就是这台源出的, 用展示名 (保持
// "SZ" 这类可读标签); 不一致 → 数据是别的节点出的, 按 finalHost 记账,
// 并尽量翻译成集群里的节点显示名 (t.nameMap, 如 "HK200")。
// 修复前: 无论 302 到哪, 全部字节都记在入口源上 —— 真实集群里 HK 出
// 了一半字节, UI 却只显示 SZ 一个节点。
func (t *task) servingLabel(src Source, finalHost string) string {
	ownHost := sourceHost(src)
	if finalHost != "" && finalHost != ownHost {
		if t.nameMap != nil {
			if name, ok := t.nameMap[finalHost]; ok && name != "" {
				return name
			}
		}
		return finalHost
	}
	if src.Label != "" {
		return src.Label
	}
	if finalHost != "" {
		return finalHost
	}
	return ownHost
}

// noteThroughput: 更新源吞吐 EWMA (新样本权重 1/4, 首样本直接定标)。
// 存 B/s 整型; 0 = 未知 (还没完成过任何段)。
func noteThroughput(ss *sourceState, n int64, elapsed time.Duration) {
	if elapsed <= 0 || n <= 0 {
		return
	}
	sample := n * int64(time.Second) / int64(elapsed)
	for {
		old := ss.speed.Load()
		next := sample
		if old > 0 {
			next = old - old/4 + sample/4
		}
		if ss.speed.CompareAndSwap(old, next) {
			return
		}
	}
}

// recordSuccess: 一个分段成功落盘后的来源记账。
// v0.32.0: doneBytes 不在这里计 —— chunkWriter 写入时已逐块计入 (旧版
// 整段落盘后一次 Add, 流式后重复计会双倍)。
func (t *task) recordSuccess(ss *sourceState, label, host string, n int64, elapsed time.Duration) {
	noteThroughput(ss, n, elapsed)
	st := t.statFor(label, host)
	st.bytes.Add(n)
	st.segs.Add(1)
	ss.bytes.Add(n)
	ss.segs.Add(1)
	ss.fails.Store(0)
	ss.down.Store(false)
}

// statFor: 取 (或建) 某来源的统计桶。host = 节点 host:port (建桶时钉住,
// 供详情页禁用按钮用; 空 = 旧调用兼容)。
func (t *task) statFor(label, host string) *nodeStat {
	t.statMu.Lock()
	defer t.statMu.Unlock()
	st, ok := t.perNode[label]
	if !ok {
		st = &nodeStat{host: host}
		t.perNode[label] = st
	}
	if host != "" && st.host == "" {
		st.host = host // 旧桶补上 host (v0.19.0 升级兼容)
	}
	return st
}

// ---- 自动重试 (v0.17.0) ------------------------------------------------

// 任务级失败 (分段/单流重试耗尽) 后按退避表自动重启。指数退避: 1/5/15 分钟,
// 最多 3 次 —— 服务器重启/网络抖动/宽带重拨这类分钟级故障都能自愈, 硬错误
// (404/磁盘满) 3 次后停在失败态等人工。手动点「继续」立即重置计数 (用户
// 介入 = 环境已确认恢复)。退避表包级原子指针, 测试注入毫秒级 (v0.33.0
// 原子化, 理由同上方节奏注入点)。
var autoRetryBackoffPtr atomic.Pointer[[3]time.Duration]

func init() {
	autoRetryBackoffPtr.Store(&[3]time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute})
}

// scheduleAutoRetry: 任务失败落地后排程下一次自动重试 (超过次数上限不排)。
func (t *task) scheduleAutoRetry(maxN int) {
	tbl := autoRetryBackoffPtr.Load()
	t.mu.Lock()
	if t.removed || maxN <= 0 || t.retryN >= maxN {
		t.retryAt = time.Time{}
		t.mu.Unlock()
		return
	}
	// v0.30.3: 索引钳制 —— SetAutoRetryMax 允许 1-20, 退避表只有 3 档;
	// 超出后停在最后一档 (15 分钟), 不钳制 = index out of range 进程崩溃。
	i := t.retryN
	if i >= len(*tbl) {
		i = len(*tbl) - 1
	}
	t.retryAt = time.Now().Add((*tbl)[i])
	t.retryN++
	t.mu.Unlock()
}

// retryInSec: 距下次自动重试的秒数 (无排程返回 0)。
func (t *task) retryInSec() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.retryAt.IsZero() {
		return 0
	}
	d := time.Until(t.retryAt)
	if d < 0 {
		return 0
	}
	return int64(d.Seconds()) + 1
}

// ---- 任务级节点禁用 (v0.19.0) ------------------------------------------

// SetNodeBlocked: 禁用/启用一个节点 (host:port)。返回操作前的状态。
func (t *task) SetNodeBlocked(host string, blocked bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.blocked == nil {
		t.blocked = map[string]bool{}
	}
	prev := t.blocked[host]
	if blocked {
		t.blocked[host] = true
	} else {
		delete(t.blocked, host)
	}
	return prev
}

// blockedSnapshot: 禁用集合快照 (每次抓取前拷贝, 避免共享 map 并发变更;
// 空集合返回 nil 省一次传递)。
func (t *task) blockedSnapshot() map[string]bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.blocked) == 0 {
		return nil
	}
	out := make(map[string]bool, len(t.blocked))
	for h := range t.blocked {
		out[h] = true
	}
	return out
}

// isBlocked: host 是否被任务禁用。
func (t *task) isBlocked(host string) bool {
	if host == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.blocked[host]
}

// retryLoop: Manager 巡回 —— 到点的自动重试任务清错重启。5s tick 对
// 分钟级退避足够; requestStart 内部处理并发槽位 (满了自动排队)。
func (m *Manager) retryLoop() {
	tk := time.NewTicker(time.Duration(retryTick.Load()))
	defer tk.Stop()
	for range tk.C {
		m.mu.Lock()
		ids := append([]string(nil), m.order...)
		m.mu.Unlock()
		for _, id := range ids {
			t := m.task(id)
			if t == nil {
				continue
			}
			t.mu.Lock()
			due := !t.retryAt.IsZero() && !time.Now().Before(t.retryAt) &&
				t.errStr != "" && !t.removed
			if due {
				t.retryAt = time.Time{}
				t.errStr = "" // 清错 → status 回 paused, requestStart 接续
			}
			// v0.20.0: 定时任务到点自动启动 (startedAt 零值 = 从未跑过)
			schedDue := !t.startAt.IsZero() && !t.startAt.After(time.Now()) &&
				t.startedAt.IsZero() && t.errStr == "" && !t.removed
			t.mu.Unlock()
			if due {
				m.requestStart(t)
			}
			if schedDue {
				m.requestStart(t)
			}
		}
	}
}

// errTaskRemoved: 流式落盘中途任务被移除 —— fetchRange 立即中止, 不把
// 数据写进"已删除的半截文件" (v0.30.1 语义的流式版)。
var errTaskRemoved = errors.New("任务已移除")

// writeErr: 流式落盘失败 (磁盘满/权限/句柄被占) —— 与网络错误区分:
// 调用方对它不拆段、不罚源 (盘的问题不是源的问题), 也不保留部分进度
// (写入中断处之后的字节不可信)。
type writeErr struct{ err error }

func (e *writeErr) Error() string { return e.err.Error() }
func (e *writeErr) Unwrap() error { return e.err }

// chunkWriter: 流式段落盘写入器 (v0.32.0 边拉边写)。
//
// 逐块 WriteAt 到复用句柄 —— 旧版整段缓冲后一次写盘, 8 连接 × 16MB 段
// = 128MB 内存峰值。句柄复用的 v0.17.0 背景: 任务生命周期内持有一个
// O_RDWR 句柄 (Go 打开的文件共享读, 不影响用户预览半成品), worker 池
// 收尾时关闭; 旧版每段开/关, Windows 上 Defender hook 句柄关闭, 段密
// 集时有感。
//
// doneBytes 在**写入时**推进: 大段下一个段要传几十秒, 旧版只在段完成
// 时跳变 —— 速度采样 (States 每 600ms 算 ΔdoneBytes) 在传输期间显示 0。
// 段完成时的记账 (recordSuccess) 因此不再重复计 doneBytes。
type chunkWriter struct {
	t     *task
	start int64 // 本段在文件中的起始偏移
	off   int64 // 本段已写入字节数
}

func (cw *chunkWriter) Write(p []byte) (int, error) {
	cw.t.mu.Lock()
	if cw.t.removed {
		// v0.30.1: RemoveEx 已删文件/正在删 → 丢弃数据不落盘
		// (O_CREATE 会把"已删除的半截文件"复活出来)
		cw.t.mu.Unlock()
		return 0, errTaskRemoved
	}
	f := cw.t.f
	if f == nil {
		if err := os.MkdirAll(filepath.Dir(cw.t.outPath), 0o755); err != nil {
			cw.t.mu.Unlock()
			return 0, &writeErr{err}
		}
		var oerr error
		f, oerr = os.OpenFile(cw.t.outPath, os.O_CREATE|os.O_RDWR, 0o644)
		if oerr != nil {
			cw.t.mu.Unlock()
			return 0, &writeErr{oerr}
		}
		cw.t.f = f
	}
	cw.t.mu.Unlock()
	if _, werr := f.WriteAt(p, cw.start+cw.off); werr != nil {
		return 0, &writeErr{werr}
	}
	cw.off += int64(len(p))
	cw.t.doneBytes.Add(int64(len(p)))
	return len(p), nil
}

// splitProgressPrefix: 流式部分进度结算 (v0.32.0) —— 段 [start, start+n)
// 已确认落盘, 把占用的段切成完成前段 (done) + 待续尾段, 返回尾段的下标
// (无尾段 = -1)。旧版整段缓冲下传输中断丢掉全部已拉字节; 流式后中断即
// 结算, 已写盘的字节永不重拉。
//
// 幂等性: 前缀持久化进状态文件后, 重启恢复只补尾段; 持久化前崩溃 →
// 整段重拉 (同偏移覆盖写, 内容一致)。字节账已在 chunkWriter 写入时计入
// doneBytes, 这里只改段表 (来源记账由调用方做)。
func (t *task) splitProgressPrefix(idx int, ch chunk, n int64, label string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if idx < 0 || idx >= len(t.chunks) || n <= 0 || ch.start+n-1 > ch.end {
		return -1
	}
	// v0.35.5: 尾段追加同样受 maxChunks 闸 (对齐 splitChunk/shrinkPending)。
	// 到闸时保留原段整体待重拉 —— 前缀 n 字节已落盘, 全段重拉按同偏移
	// 覆盖写, 内容幂等; 绝不能丢弃尾段 (段表少一段 = 缺一块还标完成)。
	if len(t.chunks) >= maxChunks {
		return -1
	}
	t.chunks[idx] = chunk{start: ch.start, end: ch.start + n - 1, done: true, by: label}
	if ch.start+n > ch.end {
		return -1
	}
	t.chunks = append(t.chunks, chunk{start: ch.start + n, end: ch.end})
	return len(t.chunks) - 1
}

// closeFile: 关闭复用句柄 (worker 池收尾 / Remove 时调用; 幂等)。
func (t *task) closeFile() {
	t.mu.Lock()
	f := t.f
	t.f = nil
	t.mu.Unlock()
	if f != nil {
		_ = f.Close()
	}
}

// worker: 分段抓取循环。
func (t *task) worker(m *Manager, cl *Client, gen int) {
	for {
		if t.stale(gen) {
			return
		}
		idx, allDone := t.claimChunk()
		if allDone {
			// v0.25.4: 完成收尾统一在 launch 的 finisher (单点) —— 旧版
			// 每个空闲 worker 都会走到这里, 收尾逻辑被执行 N 遍
			// (8 连接任务 = 历史记 8 条)。
			return
		}
		if idx < 0 {
			// 分段都被别的 worker 占着 → 等一会再看 (退出就少一个并发)
			select {
			case <-t.ctx.Done():
				return
			case <-time.After(time.Duration(chunkRetryGap.Load())):
			}
			continue
		}
		if !t.runChunk(m, cl, idx, gen) {
			return
		}
	}
}

// splitChunk: 把传不完的分段一分为二 (自适应降速)。
//
// AFD 面板的 WriteTimeout 是 60s —— 一段 8MB 在低于 ~136KB/s 的链路上永远
// 传不完, 重试多少次都是死路。拆小才有机会传完 (拆到 256KB 为止)。
// 返回 false = 已经太小, 或段数已达上限, 拆不动了。
func (t *task) splitChunk(idx int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if idx < 0 || idx >= len(t.chunks) {
		return false
	}
	ch := t.chunks[idx]
	if ch.end-ch.start+1 <= minSplitSize || len(t.chunks) >= maxChunks {
		return false
	}
	mid := ch.start + (ch.end-ch.start)/2
	t.chunks[idx] = chunk{start: ch.start, end: mid}
	t.chunks = append(t.chunks, chunk{start: mid + 1, end: ch.end})
	return true
}

// shrinkPending: 一次踩坑, 后面别再踩 —— 把还没开始的段一并拆到 size 以内。
//
// 只动没开始也没完成的段: 正在下载的段归它的 worker 管 (见 splitChunk),
// 抢着改它的边界会让"已完成"的记账对不上, 漏下一块数据。
func (t *task) shrinkPending(size int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if size < minSplitSize {
		size = minSplitSize
	}
	var idxs []int
	for i := range t.chunks {
		ch := t.chunks[i]
		if ch.done || ch.busy {
			continue
		}
		if ch.end-ch.start+1 <= size {
			continue
		}
		idxs = append(idxs, i)
	}
	for _, i := range idxs {
		if len(t.chunks) >= maxChunks {
			return
		}
		ch := t.chunks[i]
		mid := ch.start + (ch.end-ch.start)/2
		t.chunks[i] = chunk{start: ch.start, end: mid}
		t.chunks = append(t.chunks, chunk{start: mid + 1, end: ch.end})
	}
}

// runChunk: 抓一个分段 (失败时换源重试)。返回 false = 该 worker 收工。
// diskFreeFnHook: 磁盘余量函数的测试钩子 (nil = 用真 DiskFree; atomic 防
// race 检测器报读写竞态)。
var diskFreeFnHook atomic.Pointer[func(string) int64]

// diskSpaceCheck: 落盘前磁盘余量预检 (v0.36.0) —— 中途写满盘 = 写失败 +
// 段表回退 + 半成品损坏风险; 提前报错用户还来得及清理。free < 0 = 平台
// 未知 (非 Windows) → 跳过。
func (t *task) diskSpaceCheck() (int64, bool) {
	free := int64(-1)
	if f := diskFreeFnHook.Load(); f != nil {
		free = (*f)(t.outPath)
	} else {
		free = DiskFree(t.outPath)
	}
	if free < 0 {
		return -1, true
	}
	return free, free >= minDiskFree
}

// failDiskFull: 磁盘空间不足的任务级失败 (不罚源不重试 —— 换源/重拉都
// 解不了空间问题), 对齐 writeErr 的短路语义。
func (t *task) failDiskFull(free int64) {
	t.mu.Lock()
	t.errStr = fmt.Sprintf("磁盘空间不足 (剩余 %s, 需预留 %s), 请清理磁盘后重试", humanBytes(free), humanBytes(minDiskFree))
	t.paused = true
	t.mu.Unlock()
	t.logf("磁盘空间不足: 剩余 %s", humanBytes(free))
}

func (t *task) runChunk(m *Manager, cl *Client, idx int, gen int) bool {
	t.mu.Lock()
	ch := t.chunks[idx]
	t.mu.Unlock()

	// v0.36.0: 磁盘余量预检 (每次领段一次, syscall µs 级) —— 提前于任何
	// 落盘动作, 不给"写满盘"的机会。
	if free, ok := t.diskSpaceCheck(); !ok {
		t.mu.Lock()
		t.chunks[idx].busy = false
		t.mu.Unlock()
		t.failDiskFull(free)
		return false
	}

	maxAttempts := MaxChunkRetry
	if len(t.sources) > 0 {
		maxAttempts = MaxChunkRetry * len(t.sources)
	}
	var lastErr error
	pausedByUser := false
	pinRetries := 0 // 锁定入口时的纯路由重试 (不消耗 attempt 预算)
	tried := map[*sourceState]bool{}
	for attempt := 0; attempt <= maxAttempts; attempt++ {
		if t.stale(gen) {
			// v0.25.4: 归还占用再退 (stale = 新一代已在跑) —— 旧版直接
			// return, 段的 busy 标志泄漏, 新 worker 永远领不到这段,
			// 任务卡在"差一段"且不报错不完成 (暂停→继续竞态即触发)。
			t.mu.Lock()
			t.chunks[idx].busy = false
			t.mu.Unlock()
			return false
		}
		t.mu.Lock()
		paused := t.paused
		t.mu.Unlock()
		if paused {
			lastErr = errors.New("已暂停")
			pausedByUser = true
			break
		}
		ss := t.pickSource(ch.start)
		if ss == nil {
			lastErr = errors.New("所有源均不可用")
			break
		}
		if tried[ss] && len(tried) >= len(t.sources) {
			// 所有源都试过一轮 → 退避后重试下一轮
			tried = map[*sourceState]bool{}
			select {
			case <-t.ctx.Done():
				t.releaseChunk(idx) // v0.25.4: 退出前归还占用
				return false
			case <-time.After(time.Duration(attempt+1) * time.Duration(chunkRetryBackoff.Load())):
			}
		}
		tried[ss] = true

		amScout := t.awaitRecon()
		fetchStart := time.Now()
		ctx, cancel := context.WithTimeout(t.ctx, chunkTimeout)
		ph := &pauseHandle{cancel: cancel}
		t.mu.Lock()
		t.fetchCancels = append(t.fetchCancels, ph)
		src := ss.src // v0.35.5: t.mu 下取源快照 (凭证刷新并发写 ss.src, 见 refreshAfdCreds)
		t.mu.Unlock()
		// v0.32.0: 边拉边写 —— chunkWriter 逐块落盘并推进 doneBytes,
		// fetchRange 返回已交付字节数 (中断时 > 0 = 部分进度)。
		cw := &chunkWriter{t: t, start: ch.start}
		n, host, err := cl.fetchRange(ctx, src, ch.start, ch.end, t.pinHost, t.blockedSnapshot(), t.size, cw)
		cancel()
		t.mu.Lock()
		for i, c := range t.fetchCancels {
			if c == ph {
				t.fetchCancels = append(t.fetchCancels[:i], t.fetchCancels[i+1:]...)
				break
			}
		}
		t.mu.Unlock()
		fetchElapsed := time.Since(fetchStart)
		// 侦察结算: 数据来自入口自身 = 有效基线, 开门; 被调度指去别的
		// 节点 = 样本无效, 换人再来 (那个段已完成落盘, 不浪费)。
		t.endRecon(amScout, err == nil && (host == "" || host == sourceHost(src)))

		if err == nil {
			// v0.30.1: RemoveEx 已删文件/正在删 → 丢弃数据不落盘
			// (chunkWriter 的 O_CREATE 会把"已删除的半截文件"复活出来)
			t.mu.Lock()
			gone := t.removed
			t.mu.Unlock()
			if gone {
				t.releaseChunk(idx) // v0.34.0: 对齐 errTaskRemoved 路径 (busy 卫生)
				return false
			}
			// v0.32.0: 数据已由 chunkWriter 边拉边写落盘 (doneBytes 写入时
			// 已逐块计入), 这里只做来源记账与段完成标记。
			label := t.servingLabel(src, host)
			t.recordSuccess(ss, label, host, n, fetchElapsed)
			t.mu.Lock()
			t.chunks[idx].done = true
			t.chunks[idx].by = label
			t.mu.Unlock()
			t.saveStateDebounced()
			return true
		}
		lastErr = err
		// v0.32.0: 落盘中途任务被移除 → 静默退出 (不记源失败不报错)。
		if errors.Is(err, errTaskRemoved) {
			t.releaseChunk(idx)
			return false
		}
		var werr *writeErr
		if !errors.As(err, &werr) && n > 0 {
			// v0.32.0 部分进度保留: 已写盘的 n 字节切成完成前段, 尾段交回
			// 段池由任一 worker 续抓。本 claim 到此终结 —— 重试循环的 ch
			// 还是旧范围, 继续用会把前缀整段重拉 (覆盖写, 白传)。
			label := t.servingLabel(src, host)
			pendingIdx := t.splitProgressPrefix(idx, ch, n, label)
			// v0.34.0: 前缀字节记入来源账 (doneBytes 已由 chunkWriter 写入
			// 时计; 段数不计 —— 部分不是完整段)。不记则来源均衡与慢源降级
			// 长期失真。
			st := t.statFor(label, host)
			st.bytes.Add(n)
			ss.bytes.Add(n)
			// v0.30.1: 暂停取消 → 暂停收尾 (不拆尾段不罚源)。Pause 的
			// saveState 在取消信号前已跑旧段表, 前缀切分要自己落盘。
			if errors.Is(err, context.Canceled) {
				t.mu.Lock()
				paused := t.paused
				removed := t.removed
				t.mu.Unlock()
				if removed {
					t.releaseChunk(idx)
					return false
				}
				if paused {
					lastErr = errors.New("已暂停")
					pausedByUser = true
					t.saveState()
					break
				}
			}
			// 传输中断 (段太大 / 链路不稳) → 对齐旧规则: 首次中断把剩余
			// 尾段拆小 (WriteTimeout 悬崖), 该源吞吐 EWMA 减半。只对入口
			// 直连生效 (v0.8.8: 调度目标节点慢 ≠ 段太大, 见下注)。
			if isTransferError(err) && attempt == 0 && (host == "" || host == sourceHost(src)) {
				ss.speed.Store(ss.speed.Load() / 2)
				half := (ch.end - (ch.start + n) + 1) / 2
				if pendingIdx >= 0 && t.splitChunk(pendingIdx) {
					t.shrinkPending(half) // 还没开始的段一并拆小
				}
			}
			t.saveState()
			return true
		}
		if errors.As(err, &werr) {
			// v0.34.0: 落盘失败 (磁盘满/权限) 对换源与重拉都无意义 —— 直接
			// 终止本 claim 走任务级失败收尾 (自动重试留给用户清出空间后
			// 自愈)。旧版落入普通失败路径: 罚源 + 同段从头重拉 (chunkWriter
			// 已计入的 doneBytes 同偏移重复累计, UI 进度虚超 100%)。
			lastErr = err
			break
		}
		// 以下 n == 0 的路径: 原有重试语义不变。
		// v0.30.1: 暂停取消的在途请求 → 直接走暂停收尾, 不记源失败
		// (否则反复暂停/继续会把源误停用)
		if errors.Is(err, context.Canceled) {
			t.mu.Lock()
			paused := t.paused
			removed := t.removed
			t.mu.Unlock()
			if removed {
				t.releaseChunk(idx)
				return false
			}
			if paused {
				lastErr = errors.New("已暂停")
				pausedByUser = true
				break
			}
		}
		if errors.Is(err, errRangeUnsupported) {
			// 服务器忽略 Range —— 分段方案在这条源上不成立。
			lastErr = fmt.Errorf("%v (该地址不支持分段下载, 已改用单源)", err)
			ss.fails.Add(1)
			break
		}
		if errors.Is(err, errBadContentRange) {
			// 服务器给错了偏移 —— 重试也不会对, 立刻失败 (也不能落盘)。
			ss.fails.Add(1)
			break
		}
		// 传输中断 (段太大 / 链路不稳) → 把段拆小重试。
		// 只在第一次遇到这类错误时拆: 拆完还失败说明不是段的问题。
		// 同时把该源吞吐 EWMA 减半 —— 超时本身就是"太慢"的证据,
		// 让选源尽快把它降级, 别等它慢慢凑样本。
		// v0.8.8: 只对**入口直连**的超时拆段。被调度指到其它节点时的
		// 超时说明的是"那台节点慢", 不是"段太大" —— 旧逻辑照样全局
		// 拆段, 段数曾从 781 级联爆炸到 3612, 碎段放大每请求的调度
		// 开销, 整任务速度崩掉。旁路探测 (maybeSideProbe) 会把它降级。
		if isTransferError(err) && attempt == 0 && (host == "" || host == sourceHost(src)) {
			ss.speed.Store(ss.speed.Load() / 2)
			half := (ch.end - ch.start + 1) / 2
			if t.splitChunk(idx) {
				t.shrinkPending(half) // 还没开始的段一并拆小
				t.saveState()
				return true // 拆完继续干别的段
			}
		}
		// v3.19.77 调度竞态: 被指到的节点恰好没这文件时对 302 请求回 404,
		// 服务端文档明确"客户端判失败后重连原调度 URL, 调度器另挑一台"。
		// 这是调度层的正常抖动, 不罚入口源 —— 否则几轮竞态就能把健康的
		// 面板源打成"已停用", 多源任务反而失去轮转能力。
		// 锁定入口节点时拒跟到其它节点的 302 同理: 重连直至命中入口。
		var he *HTTPError
		if errors.Is(err, errDispatchPinned) {
			// 轮询计数全局原子递增, 下一发 ~对半命中入口; 32 次封顶防极端。
			lastErr = err
			if pinRetries < 32 {
				pinRetries++
				attempt-- // 偏好路由不是故障, 不消耗重试预算
				select {
				case <-t.ctx.Done():
					t.releaseChunk(idx) // v0.25.4: 退出前归还占用
					return false
				case <-time.After(50 * time.Millisecond):
				}
				continue
			}
		} else if errors.As(err, &he) && he.Code == http.StatusNotFound &&
			host != "" && host != sourceHost(src) {
			lastErr = fmt.Errorf("%v (302 目标节点暂无此文件, 重连调度 URL 另挑一台)", err)
		} else {
			ss.fails.Add(1)
			if ss.fails.Load() >= int64(MaxChunkRetry) {
				ss.down.Store(true) // 该源连续失败超限 → 停用
				t.logf("源 %s 连续失败停用", sourceHost(src))
			}
			var he *HTTPError
			if errors.As(err, &he) && he.Code == http.StatusUnauthorized && src.Kind == "afd" {
				m.markUnauthorized()
			}
		}
		select {
		case <-t.ctx.Done():
			t.releaseChunk(idx) // v0.25.4: 退出前归还占用
			return false
		case <-time.After(time.Duration(chunkRetryGap.Load())):
		}
	}

	t.mu.Lock()
	// 用户主动暂停不是错误 —— 别把任务标成"失败" (界面上会显示红色报错)
	if !pausedByUser {
		t.errStr = fmt.Sprintf("分段 [%d-%d] 重试 %d 次仍失败: %v", ch.start, ch.end, maxAttempts, errText(lastErr))
	}
	t.paused = true
	t.chunks[idx].busy = false
	t.mu.Unlock()
	if !pausedByUser {
		t.saveState()                         // 强制落盘 (防抖尾部可能还挂着)
		t.scheduleAutoRetry(m.AutoRetryMax()) // v0.17.0: 排程自动重试 (退避见 autoRetryBackoff)
	}
	return false
}

// streamWorker: 单流模式 (服务器忽略 Range)。
//
// 一个连接从头拉到尾, 边下边写。没有断点续传: 中途失败只能从头重下。
// v0.25.4 修复三处:
//   - 外层不再套 chunkTimeout*4 的**总时长**上限 —— 旧版任何单流下载超过
//     60 分钟必被掐断重头再来, 大文件慢链路永远下不完; 卡死检测交给
//     streamSource 内置的零字节看门狗 (30s 无字节 = 连接僵死才断)。
//   - 每次重试前轮转选源 (跳过已停用/被禁的), 旧版只在开头选一次,
//     首选源挂了就 6 次全打同一个源, 其它源干看着。
//   - 完成时校验总字节数与探测到的大小一致 (IDM 语义: 服务器提前 EOF =
//     传输失败, 不许把半截文件当成功)。
func (t *task) streamWorker(m *Manager, cl *Client, gen int) {
	t.mu.Lock()
	if len(t.chunks) == 0 {
		t.chunks = []chunk{{start: 0, end: 0}} // size 未知单流: 占位段供完成记账
	}
	t.mu.Unlock()
	// 源全部停用 (上次失败遗留) → 复位一轮再选 —— 对齐 pickSource 语义:
	// 否则自动重试启动后源仍 down, 永远卡"所有源均不可用"且不再退避。
	allDown := true
	for _, s := range t.sources {
		if !s.down.Load() {
			allDown = false
			break
		}
	}
	if allDown {
		for _, s := range t.sources {
			s.down.Store(false)
			s.fails.Store(0)
		}
	}
	var lastErr error
	pinRetries := 0
	for attempt := 0; attempt < MaxChunkRetry; attempt++ {
		if t.stale(gen) {
			return
		}
		// v0.34.0: 暂停后不进下一轮 —— 旧版循环顶只查 stale, 暂停落在
		// 重试间隔时下一轮直接 O_TRUNC 重开文件 + doneBytes 归零, 把半成品
		// 抹掉 (单流无断点, 损失为整段重下)。
		t.mu.Lock()
		p := t.paused
		t.mu.Unlock()
		if p {
			return
		}
		// 每轮重试重新选源 (跳过停用/被禁; 全停用则复位一轮) —— 旧版只在
		// worker 启动时选一次, 重试全部打在同一个源上。
		allDown = true
		for _, s := range t.sources {
			if !s.down.Load() {
				allDown = false
				break
			}
		}
		if allDown {
			for _, s := range t.sources {
				s.down.Store(false)
				s.fails.Store(0)
			}
		}
		var ss *sourceState
		for _, s := range t.sources {
			if !s.down.Load() && !t.isBlocked(sourceHost(s.src)) {
				ss = s
				break
			}
		}
		if ss == nil {
			lastErr = errors.New("所有源均不可用")
			break
		}
		// v0.36.0: 磁盘余量预检 —— 必须在 O_TRUNC 重开文件**之前** (不足时
		// 终止且不碰已有半成品)
		if free, ok := t.diskSpaceCheck(); !ok {
			t.failDiskFull(free)
			return
		}
		if err := os.MkdirAll(filepath.Dir(t.outPath), 0o755); err != nil {
			lastErr = err
			break
		}
		f, err := os.OpenFile(t.outPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			lastErr = err
			break
		}
		t.doneBytes.Store(0)
		amScout := t.awaitRecon()
		streamStart := time.Now()
		// v0.25.4: 暂停即断 (IDM 语义) —— 挂一个巡回去 cancel 本轮请求,
		// 用户按暂停后正在拉的流立刻停, 而不是等整个响应体拉完。
		// v0.25.4: 不再套总时长上限 (旧版 chunkTimeout*4 = 60 分钟封顶,
		// 大文件必死); 看门狗 + 任务 ctx 兜底。
		pctx, pcancel := context.WithCancel(t.ctx)
		pauseWatchDone := make(chan struct{})
		go func() {
			defer close(pauseWatchDone)
			tk := time.NewTicker(100 * time.Millisecond)
			defer tk.Stop()
			for {
				select {
				case <-pctx.Done():
					return
				case <-tk.C:
					t.mu.Lock()
					p := t.paused
					t.mu.Unlock()
					if p {
						pcancel()
						return
					}
				}
			}
		}()
		t.mu.Lock()
		src := ss.src // v0.35.5: t.mu 下取源快照 (凭证刷新并发写 ss.src, 见 refreshAfdCreds)
		t.mu.Unlock()
		total, host, err := cl.streamSource(pctx, src, f, func(delta int64) { t.doneBytes.Add(delta) }, t.pinHost, t.blockedSnapshot())
		pcancel()
		<-pauseWatchDone
		f.Close()
		t.endRecon(amScout, err == nil && (host == "" || host == sourceHost(src)))
		if errors.Is(err, errDispatchPinned) && pinRetries < 32 {
			// 锁定入口: 拒跟到其它节点的 302, 重连直至命中 (不消耗预算)。
			// 注意 doneBytes 已被清零重开, 无需额外处理。
			pinRetries++
			attempt--
			select {
			case <-t.ctx.Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
			continue
		}
		// v0.25.4: 暂停引发的取消不是失败 —— worker 直接退出, 状态留给
		// paused; 旧版会把 context canceled 记成源失败 + 任务报错。
		t.mu.Lock()
		wasPaused := t.paused
		t.mu.Unlock()
		if wasPaused && (errors.Is(err, context.Canceled) || err == nil) {
			return
		}
		if err == nil {
			t.mu.Lock()
			sizeKnown := t.size
			t.mu.Unlock()
			if sizeKnown > 0 && total != sizeKnown {
				// IDM 语义: 少于 Content-Length = 传输被服务器提前掐断
				// (干净 EOF 不代表完整), 当传输失败重试, 不落"成功"。
				lastErr = fmt.Errorf("%w: 单流短收 %d/%d", errShortRead, total, sizeKnown)
				t.decayThroughput(cl, ss, host)
			} else {
				label := t.servingLabel(src, host)
				noteThroughput(ss, total, time.Since(streamStart))
				t.mu.Lock()
				if t.size == 0 {
					t.size = total // size 未知单流: 完成时以实收为准 (历史/统计用)
				}
				for i := range t.chunks {
					t.chunks[i].done = true
					t.chunks[i].by = label
				}
				t.mu.Unlock()
				// 进度回调已经累加过 doneBytes —— 这里只记来源账, 不重复计字节。
				st := t.statFor(label, host)
				st.bytes.Add(total)
				st.segs.Add(1)
				ss.bytes.Add(total)
				ss.segs.Add(1)
				ss.fails.Store(0)
				ss.down.Store(false)
				return
			}
		} else {
			lastErr = err
			t.decayThroughput(cl, ss, host)
			ss.fails.Add(1)
			if ss.fails.Load() >= int64(MaxChunkRetry) {
				ss.down.Store(true)
			}
			var he *HTTPError
			if errors.As(err, &he) && he.Code == http.StatusUnauthorized && src.Kind == "afd" {
				m.markUnauthorized()
			}
		}
		select {
		case <-t.ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
	t.mu.Lock()
	t.errStr = fmt.Sprintf("单流下载失败: %v (该服务器不支持断点续传, 需从头重下)", errText(lastErr))
	t.paused = true
	t.mu.Unlock()
	t.scheduleAutoRetry(m.AutoRetryMax())
}

// decayThroughput: 传输失败/短收 = 源太慢的证据, 吞吐 EWMA 减半
// (选源尽快把它降级)。host 非空时同步衰减 host 级样本 (302 避让输入)。
func (t *task) decayThroughput(cl *Client, ss *sourceState, host string) {
	ss.speed.Store(ss.speed.Load() / 2)
	cl.decayHostThroughput(host)
}

// cleanupStateIfDone: 全部完成后删掉断点状态文件。
func (t *task) cleanupStateIfDone() {
	t.mu.Lock()
	all := true
	for i := range t.chunks {
		if !t.chunks[i].done {
			all = false
			break
		}
	}
	t.mu.Unlock()
	if all {
		// 先撤防抖尾部 (否则定时器 fire 会把刚删的状态文件写回来成孤儿),
		// 再删状态文件。stateGone 钉住竞态: timer 已 fire 还没拿到锁的场景,
		// 写回时看到 stateGone+all-done 会放弃。
		t.saveMu.Lock()
		if t.stateTimer != nil {
			t.stateTimer.Stop()
			t.stateTimer = nil
		}
		t.saveMu.Unlock()
		t.mu.Lock()
		t.stateGone = true
		t.mu.Unlock()
		_ = os.Remove(t.outPath + stateSuffix)
	}
}

// startHashing: 下载完成后后台流式计算 SHA-256 (不阻塞 UI/并发槽位)。
// 只跑一次; 大文件逐块读盘, 与 io.Copy 默认 32KB 缓冲一致。
func (t *task) startHashing(m *Manager) {
	t.mu.Lock()
	if t.hashState != "" {
		t.mu.Unlock()
		return
	}
	t.hashState = "hashing"
	t.mu.Unlock()

	go func() {
		h := sha256.New()
		var herr error
		if f, err := os.Open(t.outPath); err != nil {
			herr = err
		} else {
			// v0.30.1: 边读边检查 removed —— 任务被移除时立即释放句柄,
			// 否则 Windows 下 RemoveEx 的 os.Remove 因共享冲突静默失败,
			// 用户明确要删的文件留在磁盘上。
			buf := make([]byte, 1<<20)
			for {
				t.mu.Lock()
				removed := t.removed
				t.mu.Unlock()
				if removed {
					_ = f.Close()
					t.mu.Lock()
					t.hashState = ""
					t.mu.Unlock()
					return
				}
				n, rerr := f.Read(buf)
				if n > 0 {
					h.Write(buf[:n])
				}
				if rerr == io.EOF {
					break
				}
				if rerr != nil {
					herr = rerr
					break
				}
			}
			_ = f.Close()
		}
		t.mu.Lock()
		if herr != nil {
			t.hashState = "failed"
			t.mu.Unlock()
			return
		}
		t.sha256Hex = hex.EncodeToString(h.Sum(nil))
		t.hashState = "done"
		// v0.36.0: expectSHA256/removed 一并在 t.mu 下取快照 —— 旧版
		// `if !t.removed` 是**无锁读**, 与 Remove 的 t.mu 写构成数据竞争
		// (race 检测器在"完成后立即移除"场景稳定触发; 防抖时序变化后暴露)。
		expect := t.expectSHA256
		removed := t.removed
		t.mu.Unlock()
		// v0.20.0: 指纹算完回填历史 (recordHistory 入账时指纹还在后台算)
		m.historyBackfill(t.id, t.sha256Hex, expect)
		// v0.30.1: 指纹回写清单 —— done 任务已在清单里, 哈希算完不回写的话
		// 重启后 ✓/✗ 校验徽标永久丢失 (finisher 先于哈希完成落清单, SHA 为空)
		// v0.36.0: 防抖 (合并窗口崩溃只丢 ✓/✗ 徽标, 非关键)
		if !removed {
			m.saveManifestDebounced()
		}
	}()
}

// --- 断点状态 ---------------------------------------------------------------

type engineState struct {
	Size   int64        `json:"size"`
	Chunks []chunkState `json:"chunks"`
	// Validator v0.25.4: 远端文件变更校验串 (ETag 优先, 回退 Last-Modified)
	// —— 续传时两侧都有且不等 = 服务器文件已换, 断点作废 (IDM 的 If-Range 语义)。
	Validator string `json:"validator,omitempty"`
}

type chunkState struct {
	Start int64  `json:"start"`
	End   int64  `json:"end"`
	Done  bool   `json:"done"`
	By    string `json:"by,omitempty"`
}

// buildChunks: 按 chunkSize 切分段。
func buildChunks(total, chunkSize int64) []chunk {
	if chunkSize <= 0 {
		chunkSize = ChunkSize
	}
	// v0.30.4: 段数 ≤ maxChunks —— 自适应 16MB 段下 >64GB 文件会切出 >4096
	// 段, 超限后 splitChunk 永久拒拆, 慢链路尾段只能整段吃满超时到失败。
	// 按上限反推最小段长 (超大文件段长相应放大)。
	if total > chunkSize*maxChunks {
		chunkSize = (total + maxChunks - 1) / maxChunks
	}
	var chunks []chunk
	for start := int64(0); start < total; start += chunkSize {
		end := start + chunkSize - 1
		if end > total-1 {
			end = total - 1
		}
		chunks = append(chunks, chunk{start: start, end: end})
	}
	return chunks
}

// engineChunks: 状态文件 → 内存分段。
func engineChunks(st engineState) []chunk {
	out := make([]chunk, len(st.Chunks))
	for i, c := range st.Chunks {
		out[i] = chunk{start: c.Start, end: c.End, done: c.Done, by: c.By}
	}
	return out
}

// saveState: 落盘断点状态 (每段成功后写一次)。
//
// 两个 worker 同时完成分段时会同时写这个文件 —— os.WriteFile 是
// "截断 + 写", 并发写会把内容搅在一起 (实测出现过
// `{"size":...,"chunks":[...]}165823,"done":false}]}` 这种半截文件),
// 重启后任务就恢复不了。所以: 写操作串行化 + 先写临时文件再改名。
//
// 关键: **取快照和写文件必须在同一把锁里** —— 否则后取快照的可能先写、
// 先取快照的可能后写, 落盘的就是一份旧状态 (表现为"恢复后进度倒退")。
func (t *task) saveState() {
	t.saveMu.Lock()
	defer t.saveMu.Unlock()
	// 强制写: 取消挂着的尾部定时器 (状态即刻一致, 免得再写一遍一样的)。
	if t.stateTimer != nil {
		t.stateTimer.Stop()
		t.stateTimer = nil
	}
	t.lastStateSave.Store(time.Now().UnixNano())
	t.writeStateLocked()
}

// saveStateDebounced: 热路径 (每段落盘成功) 的防抖版 —— 500ms 内合并为
// 一次写, 尾部定时器兜底。强制点 (暂停/失败/完成/移除) 走 saveState 同步写。
func (t *task) saveStateDebounced() {
	t.saveMu.Lock()
	defer t.saveMu.Unlock()
	if t.stateTimer != nil {
		return // 已有兜底在飞, 定时器 fire 时会拿最新状态写
	}
	elapsed := time.Since(time.Unix(0, t.lastStateSave.Load()))
	if elapsed >= 500*time.Millisecond {
		t.lastStateSave.Store(time.Now().UnixNano())
		t.writeStateLocked()
		return
	}
	delay := 500*time.Millisecond - elapsed
	if delay < 50*time.Millisecond {
		delay = 50 * time.Millisecond
	}
	t.stateTimer = time.AfterFunc(delay, func() {
		t.saveMu.Lock()
		t.stateTimer = nil
		if !t.writeStateLocked() {
			t.saveMu.Unlock()
			return // 任务已被移除, 别写回来
		}
		t.lastStateSave.Store(time.Now().UnixNano())
		t.saveMu.Unlock()
	})
}

// writeStateLocked: 实际落盘 (saveMu 必须已持有; t.mu 短暂内嵌)。
// 返回 false = 任务已被移除 (状态文件别写回, 否则留孤儿文件)。
func (t *task) writeStateLocked() bool {
	t.mu.Lock()
	if t.removed {
		t.mu.Unlock()
		return false
	}
	if t.stateGone {
		all := true
		for i := range t.chunks {
			if !t.chunks[i].done {
				all = false
				break
			}
		}
		if all {
			// 完成清理已删过状态文件 (防抖 timer 竞态追上来) → 别重建孤儿。
			t.mu.Unlock()
			return false
		}
		t.stateGone = false // resume 后有新的未完成段 → 状态文件恢复存在
	}
	st := engineState{Size: t.size, Validator: t.validator, Chunks: make([]chunkState, len(t.chunks))}
	for i, ch := range t.chunks {
		st.Chunks[i] = chunkState{Start: ch.start, End: ch.end, Done: ch.done, By: ch.by}
	}
	t.mu.Unlock()

	b, _ := json.Marshal(st)
	// v0.35.5: 断点写盘失败不再静默 —— 带一次重试, 仍失败记入任务日志
	// (详情页可见), 进度丢失至少有迹可循。
	if err := writeFileAtomicRetry(t.outPath+stateSuffix, b); err != nil {
		t.logf("断点状态写入失败 (续传可能回退): %v", errText(err))
	}
	return true
}

// writeFileAtomic: 先写临时文件再改名 —— 写一半崩溃也不会留下半个文件。
//
// Windows 上目标文件被杀毒软件短暂占用时改名会失败, 这时退回直接覆盖写
// (内容仍然完整, 只是失去原子性)。
func writeFileAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return os.WriteFile(path, b, 0o600)
	}
	return nil
}

// writeFileAtomicRetry: writeFileAtomic + 一次重试 —— Windows 杀毒/索引器
// 短暂占用目标文件时改名失败很常见, 重试一次吃掉绝大多数瞬时失败
// (v0.35.5: 持久化写入此前全量忽略错误, 占用/磁盘满时静默丢失)。
func writeFileAtomicRetry(path string, b []byte) error {
	if err := writeFileAtomic(path, b); err == nil {
		return nil
	}
	time.Sleep(50 * time.Millisecond)
	return writeFileAtomic(path, b)
}

// loadState: 读断点状态 (不存在/损坏 → 空状态)。
func loadState(outPath string) engineState {
	b, err := os.ReadFile(outPath + stateSuffix)
	if err != nil {
		return engineState{}
	}
	var loaded engineState
	if json.Unmarshal(b, &loaded) != nil {
		return engineState{}
	}
	return loaded
}

// ---- HLS 下载 (v0.24.0) ------------------------------------------------

// buildHLSChunks: 段 i → chunks[i] (start/end 存段索引, 字节偏移无意义)。
func buildHLSChunks(n int) []chunk {
	c := make([]chunk, n)
	for i := range c {
		c[i] = chunk{start: int64(i), end: int64(i)}
	}
	return c
}

// hlsWorker: HLS 分段抓取循环 (并发下载, 交给按序写入者记账)。
func (t *task) hlsWorker(m *Manager, cl *Client, gen int) {
	// v0.30.3 的 hlsWorkers 计数只 Store 从不递减 → 写入者的"worker 全灭"
	// 分支永不触发 (死代码), 全部 worker 失败退出后写入者永远卡 cond.Wait,
	// 任务假死 "down" 且槽位泄漏。v0.30.3 补丁补全: 每条退出路径递减+唤醒。
	defer func() {
		t.hlsWorkers.Add(-1)
		t.mu.Lock()
		if t.hlsCond != nil {
			t.hlsCond.Broadcast()
		}
		t.mu.Unlock()
	}()
	// v0.36.0: 源快照 —— 段/key 请求带源凭证与站点认证头 (worker 存活期
	// sources[0] 不变, t.mu 下取一次即可)。
	t.mu.Lock()
	src := t.sources[0].src
	t.mu.Unlock()
	for {
		if t.stale(gen) {
			return
		}
		// v0.25.4: 响应暂停 —— 旧版 hlsWorker 不看 paused 标志, 界面显示
		// "已暂停"流量却还在跑, 只有点继续 (换代) 才停得下来。
		t.mu.Lock()
		paused := t.paused
		t.mu.Unlock()
		if paused {
			return
		}
		idx, allDone := t.claimChunk()
		if allDone {
			return // 写入者收尾 (cleanup/hash/history 在 launch 收尾统一走)
		}
		if idx < 0 {
			select {
			case <-t.ctx.Done():
				return
			case <-time.After(150 * time.Millisecond):
			}
			continue
		}
		t.mu.Lock()
		seg := t.hls[idx]
		t.mu.Unlock()
		// v0.36.0: 磁盘余量预检 (按段, µs 级)
		if free, ok := t.diskSpaceCheck(); !ok {
			t.failDiskFull(free)
			return
		}
		amScout := t.awaitRecon()
		// v0.36.0: 段级重试 —— 单段瞬时失败 (网络抖动/单段 502) 退避重拉
		// 2 次 (1s/2s), 不再一触即炸整个任务 (对齐 runChunk 的段级重试);
		// 每次尝试都注册 fetchCancels, 暂停即断流对重试同样生效。
		var data []byte
		var err error
		for attempt := 0; attempt < 3; attempt++ {
			if attempt > 0 {
				t.mu.Lock()
				p := t.paused
				t.mu.Unlock()
				if p || t.stale(gen) || t.ctx.Err() != nil {
					break // 暂停/移除/换代不重试
				}
				select {
				case <-t.ctx.Done():
					return
				case <-time.After(time.Duration(attempt) * time.Second):
				}
			}
			ctx, cancel := context.WithTimeout(t.ctx, chunkTimeout)
			// v0.34.0: 注册进 fetchCancels —— Pause 的"暂停即断流" (取消在途
			// 请求) 此前对 HLS 不生效, 在途段要跑满 chunkTimeout 才停。
			ph := &pauseHandle{cancel: cancel}
			t.mu.Lock()
			t.fetchCancels = append(t.fetchCancels, ph)
			t.mu.Unlock()
			data, err = cl.fetchHLSSegment(ctx, seg, int64(idx), src)
			cancel()
			t.mu.Lock()
			for i, c := range t.fetchCancels {
				if c == ph {
					t.fetchCancels = append(t.fetchCancels[:i], t.fetchCancels[i+1:]...)
					break
				}
			}
			t.mu.Unlock()
			if err == nil {
				break
			}
		}
		t.endRecon(amScout, err == nil)
		if err != nil {
			t.mu.Lock()
			// v0.36.0: 暂停/移除/换代不算段失败 (对齐 runChunk pausedByUser)
			// —— 旧版暂停打断在途段会被记成 "HLS 段 N 下载失败" 误标 error。
			if t.paused || errors.Is(err, context.Canceled) || t.ctx.Err() != nil || t.stale(gen) {
				t.chunks[idx].busy = false
				t.mu.Unlock()
				return
			}
			t.errStr = fmt.Sprintf("HLS 段 %d 下载失败: %v", idx, errText(err))
			// v0.34.0: 置 paused 让全部 worker/写入者退出 (对齐 runChunk
			// 失败路径) —— 旧版只置 errStr: worker 不认 errStr, 会把同一段
			// 无限重下 (写入者已退出, 永远无人消费), 槽位被锁死、自动重试
			// 因 running=true 永不触发, 任务假死挂满带宽。
			t.paused = true
			t.chunks[idx].busy = false
			t.mu.Unlock()
			t.saveState()
			t.scheduleAutoRetry(m.AutoRetryMax())
			return
		}
		t.mu.Lock()
		if t.hlsBuf == nil {
			t.hlsBuf = map[int][]byte{}
		}
		t.hlsBuf[idx] = data
		t.chunks[idx].busy = false
		if t.hlsCond != nil {
			t.hlsCond.Broadcast()
		}
		t.mu.Unlock()
	}
}

// hlsWriterLoop: 单写入者 —— 严格按序落盘 (TS 拼接), 写入时置 done。
// 乱序窗口内的段在崩溃时丢失记账, 恢复重下 (幂等, 文件覆盖写同内容)。
func (t *task) hlsWriterLoop(m *Manager, cl *Client, gen int) {
	t.mu.Lock()
	if t.hlsCond == nil {
		t.hlsCond = sync.NewCond(&t.mu)
	}
	total := len(t.hls)
	t.mu.Unlock()
	for {
		if t.stale(gen) {
			return
		}
		t.mu.Lock()
		// v0.25.4: 暂停也唤醒退出 (Pause/Remove 里 Broadcast) —— 旧版写入者
		// 在 cond.Wait 上只能被"新段到货"叫醒, 移除一个没新段的 HLS 任务
		// 会让写入者永远挂着, wg.Wait 不归、槽位不还、文件句柄不关。
		// v0.30.3: 谓词加 worker 存活 —— 全部 worker 失败退出后写入者不再
		// 永远卡死 (任务假死 "down", retryLoop 无法重启)。
		for t.hlsSeq < total && t.hlsBuf[t.hlsSeq] == nil && !t.removed && !t.paused && t.hlsWorkers.Load() > 0 {
			t.hlsCond.Wait()
		}
		if t.removed || t.paused || t.hlsSeq >= total {
			t.mu.Unlock()
			return
		}
		if t.hlsBuf[t.hlsSeq] == nil && t.hlsWorkers.Load() == 0 {
			// worker 全部失败退出, 当前段永远到不了货 → 收尾进重试
			t.errStr = "HLS 段下载失败 (worker 已退出)"
			t.mu.Unlock()
			t.scheduleAutoRetry(m.AutoRetryMax())
			return
		}
		data := t.hlsBuf[t.hlsSeq]
		delete(t.hlsBuf, t.hlsSeq)
		seq := t.hlsSeq
		t.mu.Unlock()

		f, err := t.hlsFile()
		if err != nil {
			t.mu.Lock()
			t.errStr = fmt.Sprintf("HLS 写盘失败: %v", err)
			t.paused = true // v0.34.0: 对齐 runChunk 失败路径 (worker 全退, 见 hlsWorker 注)
			t.mu.Unlock()
			t.scheduleAutoRetry(m.AutoRetryMax())
			if t.hlsCond != nil {
				t.hlsCond.Broadcast() // v0.30.3: 唤醒 (errStr 已置, worker 循环顶自退)
			}
			return
		}
		if _, werr := f.WriteAt(data, t.hlsWrittenBytes()); werr != nil {
			t.mu.Lock()
			t.errStr = fmt.Sprintf("HLS 写盘失败: %v", werr)
			t.paused = true // v0.34.0: 同上
			t.mu.Unlock()
			t.scheduleAutoRetry(m.AutoRetryMax())
			if t.hlsCond != nil {
				t.hlsCond.Broadcast() // v0.30.3: 唤醒
			}
			return
		}
		t.mu.Lock()
		t.hlsSeq++
		t.hlsDone += int64(len(data))
		if seq < len(t.chunks) {
			t.chunks[seq].done = true
			t.chunks[seq].by = "HLS"
		}
		t.doneBytes.Store(t.hlsDone)
		t.mu.Unlock()
		t.saveStateDebounced()
		if t.hlsSeq >= total {
			return // 全部写完 → worker 的 claimChunk allDone 走统一收尾
		}
	}
}

// hlsFile / hlsWrittenBytes: 落盘句柄 (复用 f) 与写入游标。
func (t *task) hlsFile() (*os.File, error) {
	t.mu.Lock()
	f := t.f
	if f == nil {
		if err := os.MkdirAll(filepath.Dir(t.outPath), 0o755); err != nil {
			t.mu.Unlock()
			return nil, err
		}
		var oerr error
		f, oerr = os.OpenFile(t.outPath, os.O_CREATE|os.O_RDWR, 0o644)
		if oerr != nil {
			t.mu.Unlock()
			return nil, oerr
		}
		t.f = f
	}
	t.mu.Unlock()
	return f, nil
}

func (t *task) hlsWrittenBytes() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.hlsDone
}

// ---- 任务事件日志 (v0.25.0) ----

// logf: 追加一条时间线日志 (环形 200 条)。
func (t *task) logf(format string, args ...interface{}) {
	t.logMu.Lock()
	t.logLines = append(t.logLines, time.Now().Format("15:04:05")+" "+fmt.Sprintf(format, args...))
	if len(t.logLines) > 200 {
		t.logLines = t.logLines[len(t.logLines)-200:]
	}
	t.logMu.Unlock()
}

// Logs: 日志快照。
func (t *task) Logs() []string {
	t.logMu.Lock()
	defer t.logMu.Unlock()
	out := make([]string, len(t.logLines))
	copy(out, t.logLines)
	return out
}

// DoneBytes: 已完成字节 (Pause 日志展示用)。
func (t *task) DoneBytes() int64 { return t.doneBytes.Load() }

// ---- 任务事件日志 (v0.25.0) ----
