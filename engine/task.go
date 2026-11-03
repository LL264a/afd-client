package engine

// task.go — 下载任务: 分段调度 / 多源供流 / 断点状态。
//
// 两种执行形态:
//   - 分段模式 (默认): 文件切成分段, 每个分段独立选源抓取。并发度 = conns。
//   - 单流模式 (stream): 服务器忽略 Range 时启用 —— 一个连接从头拉到尾,
//     边下边写。没有断点续传 (服务器不支持 Range 就没有续传的前提)。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
	stateSuffix   = ".afdstate.json"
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
	size    int64     // 探测到的文件总长 (0 = 未知)
	bytes   atomic.Int64
	segs    atomic.Int64
	fails   atomic.Int64 // 连续失败次数
	down    atomic.Bool // 连续失败超限 → 暂停使用
	rrIndex atomic.Int64 // round-robin 游标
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

	mu       sync.Mutex
	chunks   []chunk
	paused   bool
	queued   bool
	errStr   string
	speed    float64
	lastDone int64
	lastT    time.Time
	gen      int // worker 代次 —— 暂停/继续时 +1, 老 worker 自行退出
	running  bool
	removed  bool
	resumeReq bool // 暂停后用户点了继续 → 上一轮 worker 退出时接上
	stream   bool
	chunkSize int64

	slotHeld bool // 占用着并发槽位 (由 Manager.mu 保护)

	doneBytes atomic.Int64
	perNode   map[string]*nodeStat
	statMu    sync.Mutex

	ctx    context.Context
	cancel context.CancelFunc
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
		if best == nil || s.bytes.Load() < best.bytes.Load() {
			best = s
		}
	}
	return best
}

// recordSuccess: 一个分段成功落盘后的记账。
func (t *task) recordSuccess(ss *sourceState, label string, n int64) {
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
			m.saveManifest() // 任务完成 → 从清单里摘掉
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

		ctx, cancel := context.WithTimeout(t.ctx, chunkTimeout)
		data, host, err := cl.fetchRange(ctx, ss.src, ch.start, ch.end)
		cancel()

		if err == nil {
			if oerr := t.writeChunk(ch.start, data); oerr != nil {
				lastErr = oerr
			} else {
				label := ss.src.Label
				if label == "" {
					label = host
				}
				t.recordSuccess(ss, label, int64(len(data)))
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
			ss.fails.Add(1)
			if ss.fails.Load() >= int64(MaxChunkRetry) {
				ss.down.Store(true) // 该源连续失败超限 → 停用
			}
			var he *HTTPError
			if errors.As(err, &he) && he.Code == http.StatusUnauthorized && ss.src.Kind == "afd" {
				m.markUnauthorized()
			}
		}
		select {
		case <-t.ctx.Done():
			return false
		case <-time.After(200 * time.Millisecond):
		}
	}

	t.mu.Lock()
	t.errStr = fmt.Sprintf("分段 [%d-%d] 重试 %d 次仍失败: %v", ch.start, ch.end, maxAttempts, lastErr)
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
		ctx, cancel := context.WithTimeout(t.ctx, chunkTimeout*4)
		_, host, err := cl.streamSource(ctx, ss.src, f, func(delta int64) { t.doneBytes.Add(delta) })
		cancel()
		f.Close()
		if err == nil {
			label := ss.src.Label
			if label == "" {
				label = host
			}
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
			m.saveManifest()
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
func (t *task) saveState() {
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
	_ = os.WriteFile(t.outPath+stateSuffix, b, 0o600)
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
