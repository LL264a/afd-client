//go:build !nobt

package engine

// bt.go — BT/磁力下载 (v0.37.0, 对照 roadmap"想法"项清偿)。
//
// 唯一打破"纯标准库"惯例的文件: 引入 github.com/anacrolix/torrent
// (与服务端 afd 对齐同版本), 仅 BT 引擎使用, 其余仍纯标准库。
//
// 构建标签: `-tags nobt` 时本文件与 bt_test.go 不编译, 由 bt_nobt.go 提供
// 空实现 (镜像服务端 serve_bt.go / serve_bt_nobt.go 的模式)。用途: 本机
// w64devkit (GCC 15) 的 bigobj COFF 与 Go cgo 不兼容 (w64devkit#290),
// anacrolix 的 cgo 依赖 (go-libutp/go-llsqlite) 在 CGO_ENABLED=1 下无法
// 编译 — 而 `-race` 强制 cgo。跑并发敏感面 race 回归时用
// `go test ./engine/ -race -tags nobt -run ...` (BT 用例随之排除)。
//
// 任务模型接入 (与既有分段/单流/HLS 任务同一套生命周期):
//   - StartMagnet → createTask 变体 (bt=true, size=0, sources 空, 占位段
//     {0,0}), 走既有 requestStart/acquireSlot/pump 并发槽位与队列。
//   - btWorker 由 launch 分派 (单 worker, 非 conns 个) — gen/stale/paused
//     语义对齐既有 worker: 暂停 = worker 退出 + 从共享 client Drop 该
//     torrent (保留 <outPath>.afdbt/ 缓存目录), 继续 = 新一代 worker 重加
//     磁力并复用 per-task piece completion 缓存续传。
//   - 完成 = 占位段置 done → status() 的 (t.bt && allDone) 分支 → finisher
//     的 cleanupStateIfDone/saveManifest/recordHistory/startHashing/
//     maybeAfterDone 链路自动工作 (无需 BT 专属收尾)。
//   - BT 任务不走限速桶/多源逻辑 (无 sources 可选), conns 仅作展示。
//
// 存储布局: 每任务独立 storage (anacrolix 允许 per-torrent spec.Storage),
// 数据 + piece completion bbolt 都在 `<outPath>.afdbt/`; 单文件种子下载
// 完成后把成品搬移到 outPath 并清掉缓存目录。多文件种子明确报错
// (文件夹成品与任务的单文件 outPath 模型冲突, 见 btWorker)。

import (
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/storage"
)

// btCacheSuffix: per-task BT 缓存目录后缀 (数据 + piece completion)。
const btCacheSuffix = ".afdbt"

// btInfoWait: 等种子元数据的超时 (ns, 包级原子 — 测试注入毫秒级)。
var btInfoWait atomic.Int64

// btClientSeq: 共享 client 实例序号 (每个 client 的兜底 DataDir 独立,
// 避免 bolt 单写者锁冲突)。
var btClientSeq atomic.Int64

// btNoDHT: 测试静音开关 — 置真时共享 client 不开 DHT (不向公网 bootstrap,
// 测试环境无网也不留后台重试 goroutine 拉扯调度噪声)。生产恒 false。
var btNoDHT atomic.Bool

// btStallTimeout: GotInfo 后无字节进展的看门狗 (对齐服务端 BT 的停滞
// 语义) —— 死 swarm 不再永久占住并发槽位, 失败走自动重试退避。
const btStallTimeout = 10 * time.Minute

func init() {
	btInfoWait.Store(int64(30 * time.Second))
}

// btCacheDir: 任务的 BT 缓存目录 (<outPath>.afdbt)。
func btCacheDir(outPath string) string { return outPath + btCacheSuffix }

// validateMagnet: 校验磁力 URI。
//
// 接受: magnet:?xt=urn:btih:<40 位 hex | 32 位 base32> (v1) 与
// magnet:?xt=urn:btmh:1220<64 位 hex> (v2, BEP 52 multihash)。
// 返回 infohash 提示串 (名字兜底用) 与 dn 显示名。
func validateMagnet(uri string) (ih, dn string, err error) {
	uri = strings.TrimSpace(uri)
	if !strings.HasPrefix(strings.ToLower(uri), "magnet:?") {
		return "", "", errors.New("不是磁力链接 (magnet:? 开头)")
	}
	u, perr := url.Parse(uri)
	if perr != nil {
		return "", "", fmt.Errorf("磁力无法解析: %v", perr)
	}
	for _, xt := range u.Query()["xt"] {
		switch {
		case strings.HasPrefix(strings.ToLower(xt), "urn:btih:"):
			v := xt[len("urn:btih:"):]
			if h, ok := decodeBTHash(v, 20); ok {
				return h, u.Query().Get("dn"), nil
			}
			return "", "", errors.New("btih 信息哈希格式无效 (应为 40 位 hex 或 32 位 base32)")
		case strings.HasPrefix(strings.ToLower(xt), "urn:btmh:"):
			v := xt[len("urn:btmh:"):]
			// v2 multihash: 0x12 0x20 前缀 + 32 字节 sha256
			if strings.HasPrefix(v, "1220") && len(v) == 68 {
				if _, derr := hex.DecodeString(v); derr == nil {
					return v, u.Query().Get("dn"), nil
				}
			}
			return "", "", errors.New("btmh 信息哈希格式无效 (应为 1220 + 64 位 hex)")
		}
	}
	return "", "", errors.New("磁力缺少 xt=urn:btih:/btmh: 信息哈希")
}

// decodeBTHash: btih 值解码 (hex 40 位或 base32 32 位), 返回 hex 提示串。
func decodeBTHash(v string, wantBytes int) (string, bool) {
	if len(v) == wantBytes*2 {
		if _, derr := hex.DecodeString(v); derr == nil {
			return strings.ToLower(v), true
		}
	}
	if len(v) == 32 {
		if raw, derr := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(v)); derr == nil && len(raw) == wantBytes {
			return hex.EncodeToString(raw), true
		}
	}
	return "", false
}

// btDropGuarded: 从共享 client 摘除 torrent (兜 recover — 与 client 关闭
// 竞态时 anacrolix 会 panic, 服务端 btseed 同款防护)。once 防双重 Drop。
func btDropGuarded(tr *torrent.Torrent, once *atomic.Bool) {
	if tr == nil || !once.CompareAndSwap(false, true) {
		return
	}
	defer func() { _ = recover() }()
	tr.Drop()
}

// btClient: 共享 BT 客户端包装 (Manager 字段用它, 避免 engine.go 直接
// 依赖 anacrolix 包; 真正的 client 在 cl 里)。
type btClient struct {
	cl *torrent.Client
}

// getBTClient: Manager 级共享 BT 客户端 (懒创建)。配置对齐服务端
// downloader/btseed 的实际用法: 端口空闲随机 (0 = OS 分配)、DHT 开
// (公共 swarm 的 peer 来源)、关 UPnP 打洞 (桌面客户端不擅自改路由器)、
// MSE 加密优先 (兼容明文 peer)。所有任务共用一个 client, 每任务通过
// spec.Storage 挂独立存储, 完成即 Drop (不做种)。
func (m *Manager) getBTClient() (*torrent.Client, error) {
	m.btMu.Lock()
	defer m.btMu.Unlock()
	if m.btClient != nil {
		return m.btClient.cl, nil
	}
	cfg := torrent.NewDefaultClientConfig()
	cfg.ListenPort = 0 // 空闲随机端口
	cfg.NoDHT = btNoDHT.Load()
	cfg.DisablePEX = false
	cfg.NoDefaultPortForwarding = true
	cfg.Seed = false // 只下载; 完成即 Drop
	// per-torrent storage 挂在任务缓存目录, client 默认存储不会被用到 —
	// DataDir 指进**独立**临时目录 (避免兜底 bolt 库与其它 client/进程抢锁,
	// bbolt 单写者, 同文件并发 open 会 timeout)。
	cfg.DataDir = filepath.Join(os.TempDir(),
		fmt.Sprintf("afd-client-bt-%d-%d", os.Getpid(), btClientSeq.Add(1)))
	_ = os.MkdirAll(cfg.DataDir, 0o755)
	cfg.ExtendedHandshakeClientVersion = "AFD-Client"
	cfg.Bep20 = "-AFD0100-"
	cfg.HeaderObfuscationPolicy.Preferred = true
	cl, err := torrent.NewClient(cfg)
	if err != nil {
		return nil, err
	}
	m.btClient = &btClient{cl: cl}
	return cl, nil
}

// CloseBT: 关闭共享 BT 客户端 (测试清理用; 生产随进程退出)。
func (m *Manager) CloseBT() {
	m.btMu.Lock()
	c := m.btClient
	m.btClient = nil
	m.btMu.Unlock()
	if c != nil {
		_ = c.cl.Close()
	}
}

// StartMagnet: BT/磁力任务入口。
//
// magnetURI: magnet:?xt=urn:btih:/btmh: 链接 (v1/v2 都接受);
// name: 空则用 dn 参数, 再退回 bt-<hash 前 8 位>;
// conns: 仅作展示 (BT 连接数由 anacrolix/swarm 决定)。
// 任务创建后立即入列 (down 态, 对齐"任务先行"), 元数据在 worker 里拉取。
func (m *Manager) StartMagnet(magnetURI, name, outDir string, conns int) (string, error) {
	magnetURI = strings.TrimSpace(magnetURI)
	ih, dn, err := validateMagnet(magnetURI)
	if err != nil {
		return "", err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = dn
	}
	if name == "" {
		name = "bt-" + ih[:min(8, len(ih))]
	}
	name = sanitizeFileName(name)
	if name == "" || name == "." || name == ".." {
		name = "bt-" + ih[:min(8, len(ih))]
	}
	// createTask 变体: sources 空 / size 0 / 占位段由本函数补; deferStart
	// = bt 字段 (bt/magnet/占位段) 必须先落定再 requestStart (launch 分派
	// btWorker 读 t.bt, 迟到会被当成 0 段分段任务空转一轮)。
	id, err := m.createTask(name, "", nil, outDir, conns, 0, false, "", "", time.Time{}, nil, "", true)
	if err != nil {
		return "", err
	}
	t := m.task(id)
	if t == nil {
		return id, nil
	}
	t.mu.Lock()
	t.bt = true
	t.magnet = magnetURI
	t.chunks = []chunk{{start: 0, end: 0}} // 占位段: btWorker 完成时置 done
	t.mu.Unlock()
	// bt/magnet 同步落盘 (定型保证 — 对齐 finalizeProbing 的同步 saveManifest;
	// 防抖窗口崩溃 = 恢复任务丢了磁力链, 无法续传)
	m.saveManifest()
	t.saveState()
	m.requestStart(t)
	t.logf("BT/磁力任务已创建, 正在获取种子元数据…")
	return id, nil
}

// btWorker: BT 下载循环 (launch 分派, 单 worker)。
//
// gen/stale/paused 语义对齐既有 worker: 暂停/移除/换代 → 退出 (Drop torrent
// + 关 per-task 存储, 保留缓存目录), 继续 → launch 新一代重加磁力续传。
func (t *task) btWorker(m *Manager, gen int) {
	t.mu.Lock()
	magnet := t.magnet
	outPath := t.outPath
	t.mu.Unlock()

	cl, err := m.getBTClient()
	if err != nil {
		t.btFail(m, "创建 BT 客户端失败: %v", errText(err))
		return
	}
	cacheDir := btCacheDir(outPath)
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.btFail(m, "创建 BT 缓存目录失败: %v", errText(err))
		return
	}
	// per-task 存储: piece completion bbolt + 文件数据都在 cacheDir
	// (暂停/失败保留 → 续传复用; 完成后搬出成品并清目录)。
	pc, err := storage.NewBoltPieceCompletion(cacheDir)
	if err != nil {
		t.btFail(m, "打开 piece 完成库失败: %v", errText(err))
		return
	}
	var stClosed atomic.Bool
	st := storage.NewFileWithCompletion(cacheDir, pc)
	closeSt := func() {
		if stClosed.CompareAndSwap(false, true) {
			_ = st.Close() // 关 bolt 句柄 (Windows 下不关目录删不掉)
		}
	}
	defer func() {
		closeSt()
		// Remove 路径 (ctx 取消 = Remove 专属) 补删缓存目录 — Remove 里的
		// 首次 RemoveAll 可能因 bolt 句柄未关而失败。
		if t.ctx.Err() != nil {
			t.mu.Lock()
			removed := t.removed
			t.mu.Unlock()
			if removed {
				btCleanupCacheDir(outPath)
			}
		}
	}()

	spec, err := torrent.TorrentSpecFromMagnetUri(magnet)
	if err != nil {
		t.btFail(m, "磁力解析失败: %v", errText(err))
		return
	}
	spec.Storage = st
	tr, _, err := cl.AddTorrentSpec(spec)
	if err != nil {
		t.btFail(m, "添加磁力失败: %v", errText(err))
		return
	}
	var dropped atomic.Bool
	defer btDropGuarded(tr, &dropped)

	t.logf("已加入 BT 客户端, 等待种子元数据 (最长 %s)…", time.Duration(btInfoWait.Load()))
	deadline := time.NewTimer(time.Duration(btInfoWait.Load()))
	defer deadline.Stop()
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-tr.GotInfo():
			t.btDownload(m, gen, tr, cacheDir, outPath, closeSt, &dropped)
			return
		case <-deadline.C:
			t.btFail(m, "获取种子元数据超时")
			return
		case <-tick.C:
			if t.btWorkerStale(gen) {
				return // 暂停/移除/换代: defer 收尾 (Drop + 关存储), 缓存目录保留
			}
		case <-t.ctx.Done():
			return
		}
	}
}

// btDownload: 元数据就绪后的下载循环 (单文件校验 → 磁盘预检 → 拉取 →
// 完成/暂停/停滞收尾)。
func (t *task) btDownload(m *Manager, gen int, tr *torrent.Torrent, cacheDir, outPath string, closeSt func(), dropped *atomic.Bool) {
	files := tr.Files()
	if len(files) != 1 {
		// 多文件种子: 文件夹成品与任务的单文件 outPath 模型冲突 (UI 的
		// 打开文件/重命名/SHA-256 都按单文件设计), 明确报错而非错下。
		t.btFail(m, "多文件种子暂不支持 (该种子含 %d 个文件, 仅支持单文件种子)", len(files))
		return
	}
	total := tr.Length()
	if total <= 0 {
		t.btFail(m, "种子大小无效 (%d 字节)", total)
		return
	}
	// 磁盘余量预检 (对齐 runChunk 的 failDiskFull 语义, 不罚源不重试)
	if free := DiskFree(filepath.Dir(outPath)); free >= 0 && free < total {
		t.mu.Lock()
		t.errStr = fmt.Sprintf("磁盘空间不足: 需要 %s, 目标盘仅剩 %s", humanBytes(total), humanBytes(free))
		t.paused = true
		t.mu.Unlock()
		t.logf("磁盘空间不足: 需要 %s, 目标盘仅剩 %s", humanBytes(total), humanBytes(free))
		return
	}
	t.mu.Lock()
	t.size = total
	t.mu.Unlock()
	t.logf("种子元数据就绪: %s · %s · %d 个 piece", tr.Name(), humanBytes(total), tr.Info().NumPieces())
	tr.DownloadAll() // 全部 piece Normal 优先级 (单文件种子 = 全量)

	// 进度/暂停/完成轮询。进度映射: doneBytes ← torrent.BytesCompleted(),
	// size ← torrent.Length() (对齐既有 UI 的 done/size/速度口径)。
	tk := time.NewTicker(time.Second)
	defer tk.Stop()
	peerLog := -1
	lastBytes := tr.BytesCompleted()
	lastProgress := time.Now()
	for {
		if t.btWorkerStale(gen) {
			return
		}
		select {
		case <-t.ctx.Done():
			return
		case <-tk.C:
		}
		done := tr.BytesCompleted()
		t.doneBytes.Store(done)
		stats := tr.Stats()
		if stats.ActivePeers != peerLog {
			peerLog = stats.ActivePeers
			t.logf("Peers %d (其中做种 %d) · 已完成 %s", stats.ActivePeers, stats.ConnectedSeeders, humanBytes(done))
		}
		// 停滞看门狗: 死 swarm 不再永久占住并发槽位 (对齐服务端 btStallTimeout)
		if done != lastBytes {
			lastBytes = done
			lastProgress = time.Now()
		} else if time.Since(lastProgress) > btStallTimeout {
			t.btFail(m, "BT 下载停滞 (%s 无进展), 已转失败等待自动重试", btStallTimeout)
			return
		}
		if done >= total {
			t.btFinalize(m, tr, cacheDir, outPath, total, closeSt, dropped)
			return
		}
	}
}

// btFinalize: 完成 — 成品从缓存目录搬移到 outPath, 清缓存, 置占位段 done。
// 之后 worker 返回 → launch 的 finisher 走统一收尾 (cleanupStateIfDone/
// saveManifest/recordHistory/startHashing/maybeAfterDone 自动工作)。
func (t *task) btFinalize(m *Manager, tr *torrent.Torrent, cacheDir, outPath string, total int64, closeSt func(), dropped *atomic.Bool) {
	dataPath := btDataFile(cacheDir, tr.Name())
	if dataPath == "" {
		t.btFail(m, "BT 成品文件未找到 (缓存目录异常)")
		return
	}
	final := outPath
	if _, serr := os.Stat(final); serr == nil {
		// 创建后被占用 (极少见) → auto-rename 让开, 更新任务路径/名
		t.mu.Lock()
		curName := t.name
		t.mu.Unlock()
		if p, nm := m.resolveConflict(final, curName, "auto-rename"); p != "" {
			t.mu.Lock()
			oldPath := t.outPath
			t.outPath = p
			t.name = nm
			t.mu.Unlock()
			_ = os.Remove(oldPath + stateSuffix) // 旧断点文件别留孤儿
			t.logf("目标路径已被占用, 成品另存为 %s", nm)
			final = p
		} else {
			t.btFail(m, "无法安置 BT 成品: 目标路径被占用且候选耗尽")
			return
		}
	}
	if err := os.Rename(dataPath, final); err != nil {
		t.btFail(m, "BT 成品搬移失败: %v", errText(err))
		return
	}
	// 顺序: 先 Drop (释放 anacrolix 句柄) → 关存储 (关 bolt) → 清缓存目录
	btDropGuarded(tr, dropped)
	closeSt()
	_ = os.RemoveAll(cacheDir)
	// done 语义: 占位段 done + size 已设 → status() 走 (t.bt && allDone)
	t.mu.Lock()
	for i := range t.chunks {
		t.chunks[i].done = true
		t.chunks[i].by = "BT"
	}
	t.doneBytes.Store(total)
	t.mu.Unlock()
	t.logf("BT 下载完成: %s", humanBytes(total))
}

// btDataFile: 缓存目录里的成品数据文件 (info.Name 优先, 回退 .part
// — part-files 模式下完成前数据写在 <name>.part)。
func btDataFile(cacheDir, name string) string {
	for _, cand := range []string{filepath.Join(cacheDir, name), filepath.Join(cacheDir, name+".part")} {
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	return ""
}

// btWorkerStale: BT worker 的退出条件 (对齐既有 worker 语义): 移除/换代/
// 暂停都退出 — Pause 后 Resume 会起新一代重加磁力续传。
func (t *task) btWorkerStale(gen int) bool {
	if t.ctx.Err() != nil {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.removed || t.gen != gen || t.paused
}

// btFail: BT 任务级失败 (对齐 runChunk 失败收尾: errStr + paused +
// scheduleAutoRetry; removed 时静默)。BT 失败不罚源 (无源概念)。
func (t *task) btFail(m *Manager, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	t.mu.Lock()
	if t.removed {
		t.mu.Unlock()
		return
	}
	t.errStr = msg
	t.paused = true
	t.mu.Unlock()
	t.logf("%s", msg)
	t.scheduleAutoRetry(m.AutoRetryMax())
}

// btCleanupCacheDir: 移除任务时的缓存目录清理 (best-effort — worker 若还
// 没退出, bolt 句柄未关时 Windows 删不掉; worker 退出路径会再试一次)。
func btCleanupCacheDir(outPath string) {
	_ = os.RemoveAll(btCacheDir(outPath))
}

// btNameFromMagnet: 从磁力提取展示名 (dn 参数; 无则 bt-<hash8>)。
// 前端预填用 (不强制校验, 校验在 StartMagnet)。
func btNameFromMagnet(magnetURI string) string {
	ih, dn, err := validateMagnet(magnetURI)
	if err != nil {
		return ""
	}
	if dn != "" {
		return sanitizeFileName(dn)
	}
	return "bt-" + ih[:min(8, len(ih))]
}
