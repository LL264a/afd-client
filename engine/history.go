package engine

// history.go — v0.20.0: 下载历史 (IDM 的已完成列表)。
//
// done 任务登记进 ~/.afd-client-history.json (与 manifest 语义分离:
// manifest = 未完成任务的工作集, 历史 = 已完成的归档)。上限 500 条 FIFO。
// 记录点: 分段任务收尾 (claimChunk allDone) 与单流任务成功 (streamWorker),
// 两处都经 recordHistory 统一入账。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// HistoryEntry: 一条下载历史。
type HistoryEntry struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Path       string    `json:"path"`
	Size       int64     `json:"size"`
	SHA256     string    `json:"sha256,omitempty"`
	Verify     string    `json:"verify,omitempty"` // ok | mismatch (有预期指纹时)
	ElapsedSec int64     `json:"elapsed_sec,omitempty"`
	AvgSpeed   float64   `json:"avg_speed,omitempty"` // MB/s
	Proto      string    `json:"proto,omitempty"`     // 多源下载 | AFD下载 | 直链下载 | 单流下载
	SourceURLs []string  `json:"source_urls,omitempty"`
	FinishedAt time.Time `json:"finished_at"`
}

const historyMax = 500

// recordHistory: 任务完成入账 (取快照, 不持任务锁写盘)。
func (m *Manager) recordHistory(t *task) {
	t.mu.Lock()
	var (
		name, outPath, proto string
		size                 int64
		sha, verify          string
		activeNanos          int64
	)
	proto = t.protoLabelLocked() // t.mu 已持有
	name, outPath, size = t.name, t.outPath, t.size
	sha, verify = t.sha256Hex, ""
	if t.expectSHA256 != "" && t.sha256Hex != "" {
		if strings.EqualFold(t.sha256Hex, t.expectSHA256) {
			verify = "ok"
		} else {
			verify = "mismatch"
		}
	}
	// v0.25.4: 已用时长 = 累计活跃下载时间 (暂停不算)。本轮若还在跑
	// (理论上收尾时 running 已被 finisher 置 false, 兜底补上本轮增量)。
	activeNanos = t.activeNanos.Load()
	if t.running && !t.launchedAt.IsZero() {
		activeNanos += int64(time.Since(t.launchedAt))
	}
	var urls []string
	for _, s := range t.sources {
		urls = append(urls, s.src.stripCredentials().URL)
	}
	t.mu.Unlock()

	e := HistoryEntry{
		ID: t.id, Name: name, Path: outPath, Size: size,
		SHA256: sha, Verify: verify, Proto: proto, SourceURLs: urls,
		FinishedAt: time.Now(),
	}
	if activeNanos > 0 {
		el := activeNanos / int64(time.Second)
		if el < 1 {
			el = 1
		}
		e.ElapsedSec = el
		e.AvgSpeed = float64(size) / 1e6 / float64(el)
	}

	m.histMu.Lock()
	m.hist = append(m.hist, e)
	if len(m.hist) > historyMax {
		m.hist = m.hist[len(m.hist)-historyMax:]
	}
	m.saveHistoryLocked()
	m.histMu.Unlock()
}

// saveHistoryLocked: 落盘 (histMu 必须已持有)。
// v0.35.5: 写盘失败带一次重试 (同 saveManifest) —— 此前完全静默。
func (m *Manager) saveHistoryLocked() {
	b, _ := json.MarshalIndent(m.hist, "", "  ")
	_ = writeFileAtomicRetry(m.historyPath, b)
}

// History: 全部历史 (新的在前)。
func (m *Manager) History() []HistoryEntry {
	m.histMu.Lock()
	defer m.histMu.Unlock()
	out := make([]HistoryEntry, len(m.hist))
	copy(out, m.hist)
	sort.Slice(out, func(i, j int) bool { return out[i].FinishedAt.After(out[j].FinishedAt) })
	return out
}

// ClearHistory: 清空下载历史。
func (m *Manager) ClearHistory() {
	m.histMu.Lock()
	m.hist = nil
	m.saveHistoryLocked()
	m.histMu.Unlock()
}

// RemoveHistory: 删除单条历史 (按 ID; 同 ID 多条只删最早一条)。
func (m *Manager) RemoveHistory(id string) {
	m.histMu.Lock()
	for i, e := range m.hist {
		if e.ID == id {
			m.hist = append(m.hist[:i], m.hist[i+1:]...)
			break
		}
	}
	m.saveHistoryLocked()
	m.histMu.Unlock()
}

// loadHistory: 启动时读历史文件 (不存在/损坏 = 空)。
func (m *Manager) loadHistory() {
	b, err := os.ReadFile(m.historyPath)
	if err != nil {
		return
	}
	var hist []HistoryEntry
	if json.Unmarshal(b, &hist) != nil {
		return
	}
	m.hist = hist
}

// historyFilePath: 历史文件路径 (config 同目录)。
func historyFilePath() string {
	return filepath.Join(filepath.Dir(ConfigPath()), "afd-client-history.json")
}

// protoLabel: 任务类型标签 (去协议化, v0.14.4 语义抽出来给历史共用)。
//
//	文件库任务 (有 afd 源): 多源 = 多源下载, 单源 = AFD下载
//	直链任务 (全 url 源):   直链下载; 单流模式 = 单流下载
//	BT/磁力任务 (v0.37.0):  BT/磁力
func (t *task) protoLabelLocked() string {
	// t.mu 必须已持有 (States/recordHistory 都在锁内调用; 再拿锁 = 自死锁)
	if t.bt {
		return "BT/磁力" // v0.37.0
	}
	stream := t.stream
	n := len(t.sources)
	hasAfd := false
	for _, s := range t.sources {
		if s.src.Kind == "afd" {
			hasAfd = true
			break
		}
	}
	if stream {
		return "单流下载"
	}
	if len(t.hls) > 0 {
		return "HLS 下载" // v0.24.0
	}
	if hasAfd {
		if n > 1 {
			return "多源下载"
		}
		return "AFD下载"
	}
	return "直链下载"
}

// historyBackfill: 指纹算完回填历史条目 (recordHistory 入账时哈希还在
// 后台算, 这里补 SHA-256 与自动比对结论)。
func (m *Manager) historyBackfill(id, sha, expect string) {
	if sha == "" {
		return
	}
	verify := ""
	if expect != "" {
		if strings.EqualFold(sha, expect) {
			verify = "ok"
		} else {
			verify = "mismatch"
		}
	}
	m.histMu.Lock()
	for i := len(m.hist) - 1; i >= 0; i-- {
		if m.hist[i].ID == id {
			m.hist[i].SHA256 = sha
			m.hist[i].Verify = verify
			break // 最近一条同 ID (重启恢复后同 ID 可能多条, 取最新)
		}
	}
	m.saveHistoryLocked()
	m.histMu.Unlock()
}
