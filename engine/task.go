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
)

// Source: 任务的一个下载源。
//
// 多源下载器模型: 一个任务带多个源, 客户端把分段摊给各源并发拉。
//   - Kind="url": 普通 HTTP 直链 (游客可用)
//   - Kind="afd": 某台已登录 AFD 服务器的文件直链 (带该服务器会话凭证)
type Source struct {
	URL    string `json:"url"`
	Label  string `json:"label"`  // 展示名: "SZ" / "HK" / 域名 / "外部"
	Cookie string `json:"cookie"` // afd 源: afd_session cookie
	Token  string `json:"token"`  // afd 源: Bearer 兜底
	Kind   string `json:"kind"`   // url | afd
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

	// pinHost: 非空 = 锁定入口节点 (设置「锁定入口节点」开启) —— 302 指向
	// 其它节点时立刻放弃该响应并重试 (不计源失败)。空 = 正常跟随调度。
	pinHost string

	// probeTick: 选源探测游标 —— 每 32 次选源放行一次慢源, 防止速度恢复
	// 后永远喂不到段 (饿死)。
	probeTick atomic.Int64

	// SHA-256 完整性校验 (下载完成后后台计算, 以下字段由 t.mu 保护):
	//   hashState "" | "hashing" | "done" | "failed"
	//   sha256Hex 完成后的十六进制指纹
	//   expectSHA256 预期指纹 (非空时自动比对) —— 目前 AFD 面板 /api/files
	//   还不返回文件指纹, 字段为服务端暴露指纹后预留; 为空则只记录哈希
	//   供人工比对 (IDM 的"校验"同样依赖外部指纹来源)。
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



	ctx    context.Context
	cancel context.CancelFunc
}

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
	// 全被慢源规则剔除 → 放宽 (总得有人干活)
	if best == nil {
		for i := 0; i < len(t.sources); i++ {
			s := t.sources[(int(base)+i)%len(t.sources)]
			if s.down.Load() || (s.size > 0 && start >= s.size) {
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

// recordSuccess: 一个分段成功落盘后的记账。
func (t *task) recordSuccess(ss *sourceState, label string, n int64, elapsed time.Duration) {
	noteThroughput(ss, n, elapsed)
	st := t.statFor(label)
	st.bytes.Add(n)
	st.segs.Add(1)
	ss.bytes.Add(n)
	ss.segs.Add(1)
	ss.fails.Store(0)
	ss.down.Store(false)
	t.doneBytes.Add(n)
}

// statFor: 取 (或建) 某来源的统计桶。
func (t *task) statFor(label string) *nodeStat {
	t.statMu.Lock()
	defer t.statMu.Unlock()
	st, ok := t.perNode[label]
	if !ok {
		st = &nodeStat{}
		t.perNode[label] = st
	}
	return st
}

// writeChunk: 分段落盘 (按偏移写, 不动其它字节)。
func (t *task) writeChunk(start int64, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(t.outPath), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(t.outPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.WriteAt(data, start)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

// worker: 分段抓取循环。
func (t *task) worker(m *Manager, cl *Client, gen int) {
	for {
		if t.stale(gen) {
			return
		}
		idx, allDone := t.claimChunk()
		if allDone {
			t.cleanupStateIfDone()
			t.startHashing()
			m.saveManifest() // 任务完成 → 从清单里摘掉
			m.maybeAfterDone()
			return
		}
		if idx < 0 {
			// 分段都被别的 worker 占着 → 等一会再看 (退出就少一个并发)
			select {
			case <-t.ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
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
func (t *task) runChunk(m *Manager, cl *Client, idx int, gen int) bool {
	t.mu.Lock()
	ch := t.chunks[idx]
	t.mu.Unlock()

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
				return false
			case <-time.After(time.Duration(attempt+1) * time.Second):
			}
		}
		tried[ss] = true

		amScout := t.awaitRecon()
		fetchStart := time.Now()
		ctx, cancel := context.WithTimeout(t.ctx, chunkTimeout)
		data, host, err := cl.fetchRange(ctx, ss.src, ch.start, ch.end, t.pinHost)
		cancel()
		fetchElapsed := time.Since(fetchStart)
		// 侦察结算: 数据来自入口自身 = 有效基线, 开门; 被调度指去别的
		// 节点 = 样本无效, 换人再来 (那个段已完成落盘, 不浪费)。
		t.endRecon(amScout, err == nil && (host == "" || host == sourceHost(ss.src)))

		if err == nil {
			if oerr := t.writeChunk(ch.start, data); oerr != nil {
				lastErr = oerr
			} else {
				label := t.servingLabel(ss.src, host)
				t.recordSuccess(ss, label, int64(len(data)), fetchElapsed)
				t.mu.Lock()
				t.chunks[idx].done = true
				t.chunks[idx].by = label
				t.mu.Unlock()
				t.saveState()
				return true
			}
		} else {
			lastErr = err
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
			if isTransferError(err) && attempt == 0 && (host == "" || host == sourceHost(ss.src)) {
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
						return false
					case <-time.After(50 * time.Millisecond):
					}
					continue
				}
			} else if errors.As(err, &he) && he.Code == http.StatusNotFound &&
				host != "" && host != sourceHost(ss.src) {
				lastErr = fmt.Errorf("%v (302 目标节点暂无此文件, 重连调度 URL 另挑一台)", err)
			} else {
				ss.fails.Add(1)
				if ss.fails.Load() >= int64(MaxChunkRetry) {
					ss.down.Store(true) // 该源连续失败超限 → 停用
				}
				var he *HTTPError
				if errors.As(err, &he) && he.Code == http.StatusUnauthorized && ss.src.Kind == "afd" {
					m.markUnauthorized()
				}
			}
		}
		select {
		case <-t.ctx.Done():
			return false
		case <-time.After(200 * time.Millisecond):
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
	return false
}

// streamWorker: 单流模式 (服务器忽略 Range)。
//
// 一个连接从头拉到尾, 边下边写。没有断点续传: 中途失败只能从头重下。
func (t *task) streamWorker(m *Manager, cl *Client, gen int) {
	var ss *sourceState
	for _, s := range t.sources {
		if !s.down.Load() {
			ss = s
			break
		}
	}
	if ss == nil {
		t.mu.Lock()
		t.errStr = "所有源均不可用"
		t.paused = true
		t.mu.Unlock()
		return
	}
	var lastErr error
	pinRetries := 0
	for attempt := 0; attempt < MaxChunkRetry; attempt++ {
		if t.stale(gen) {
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
		ctx, cancel := context.WithTimeout(t.ctx, chunkTimeout*4)
		_, host, err := cl.streamSource(ctx, ss.src, f, func(delta int64) { t.doneBytes.Add(delta) }, t.pinHost)
		cancel()
		f.Close()
		t.endRecon(amScout, err == nil && (host == "" || host == sourceHost(ss.src)))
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
		if err == nil {
			label := t.servingLabel(ss.src, host)
			noteThroughput(ss, t.doneBytes.Load(), time.Since(streamStart))
			// 进度回调已经累加过 doneBytes —— 这里只记来源账, 不重复计字节。
			st := t.statFor(label)
			st.bytes.Add(t.doneBytes.Load())
			st.segs.Add(1)
			ss.bytes.Add(t.doneBytes.Load())
			ss.segs.Add(1)
			ss.fails.Store(0)
			ss.down.Store(false)
			t.mu.Lock()
			for i := range t.chunks {
				t.chunks[i].done = true
				t.chunks[i].by = label
			}
			t.mu.Unlock()
			t.saveState()
			t.cleanupStateIfDone()
			t.startHashing()
			m.saveManifest()
			m.maybeAfterDone()
			return
		}
		lastErr = err
		ss.fails.Add(1)
		if ss.fails.Load() >= int64(MaxChunkRetry) {
			ss.down.Store(true)
		}
		var he *HTTPError
		if errors.As(err, &he) && he.Code == http.StatusUnauthorized && ss.src.Kind == "afd" {
			m.markUnauthorized()
		}
		select {
		case <-t.ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
	t.mu.Lock()
	t.errStr = fmt.Sprintf("单流下载失败: %v (该服务器不支持断点续传, 需从头重下)", lastErr)
	t.paused = true
	t.mu.Unlock()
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
		_ = os.Remove(t.outPath + stateSuffix)
	}
}

// startHashing: 下载完成后后台流式计算 SHA-256 (不阻塞 UI/并发槽位)。
// 只跑一次; 大文件逐块读盘, 与 io.Copy 默认 32KB 缓冲一致。
func (t *task) startHashing() {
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
			_, herr = io.Copy(h, f)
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
		t.mu.Unlock()
	}()
}

// --- 断点状态 ---------------------------------------------------------------

type engineState struct {
	Size   int64        `json:"size"`
	Chunks []chunkState `json:"chunks"`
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

	t.mu.Lock()
	if t.removed {
		// 任务已被移除 —— 别把状态文件又写回来 (否则留下孤儿状态文件)
		t.mu.Unlock()
		return
	}
	st := engineState{Size: t.size, Chunks: make([]chunkState, len(t.chunks))}
	for i, ch := range t.chunks {
		st.Chunks[i] = chunkState{Start: ch.start, End: ch.end, Done: ch.done, By: ch.by}
	}
	t.mu.Unlock()

	b, _ := json.Marshal(st)
	_ = writeFileAtomic(t.outPath+stateSuffix, b)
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
