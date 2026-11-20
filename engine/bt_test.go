//go:build !nobt

package engine

// bt_test.go — v0.37.0 BT/磁力任务回归。
//
// 范围: 磁力校验 (v1 hex/base32 + v2 btmh + 非法形态) / 任务创建与清单
// 往返 / 元数据超时路径 (可注入 btInfoWait, 不真连 swarm) / 暂停-继续
// 语义 / 同磁力进行中去重 / Remove 清缓存目录。
// **真实 swarm 不在本测试范围** (下载字节推进/多 peer 交互需人工验收,
// 见 handoff 报告的验收步骤)。

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	btMagnetV1Hex    = "magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567&dn=test-file.zip"
	btMagnetV1B32    = "magnet:?xt=urn:btih:AAAAAAAAAABBBBBBBBBBCCCCCCCCCCDD&dn=b32"
	btMagnetNoPrefix = "http://example.com/file.zip"
	btMagnetBadHash  = "magnet:?xt=urn:btih:xyz"
	btMagnetNoHash   = "magnet:?dn=only-name"
)

// btMagnetV2: v2 磁力 (btmh 1220 + 64 位 hex) — const 不能调函数, var 组装。
var btMagnetV2 = "magnet:?xt=urn:btmh:1220" + strings.Repeat("ab", 32) + "&dn=v2-file"

// btSetInfoWait: 注入元数据等待超时 (返回恢复函数)。
func btSetInfoWait(d time.Duration) func() {
	old := btInfoWait.Load()
	btInfoWait.Store(int64(d))
	return func() { btInfoWait.Store(old) }
}

// btTestMute: BT 测试静音 — 关 DHT (不向公网 bootstrap) + 注入元数据超时。
// 恢复函数一并还原两者。
func btTestMute(d time.Duration) func() {
	btNoDHT.Store(true)
	restore := btSetInfoWait(d)
	return func() { restore(); btNoDHT.Store(false) }
}

func TestBT_MagnetValidation(t *testing.T) {
	// 合法: v1 40 位 hex
	ih, dn, err := validateMagnet(btMagnetV1Hex)
	if err != nil {
		t.Fatalf("v1 hex 磁力被拒: %v", err)
	}
	if dn != "test-file.zip" {
		t.Fatalf("dn 提取错误: %q", dn)
	}
	if ih != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("v1 infohash 归一化错误: %q", ih)
	}
	// 合法: v1 32 位 base32
	if _, _, err := validateMagnet(btMagnetV1B32); err != nil {
		t.Fatalf("v1 base32 磁力被拒: %v", err)
	}
	// 合法: v2 btmh (1220 + 64 hex)
	if _, _, err := validateMagnet(btMagnetV2); err != nil {
		t.Fatalf("v2 btmh 磁力被拒: %v", err)
	}
	// 非法: 非 magnet 前缀 / 坏哈希 / 缺 xt
	if _, _, err := validateMagnet(btMagnetNoPrefix); err == nil {
		t.Fatal("http 链接不应通过磁力校验")
	}
	if _, _, err := validateMagnet(btMagnetBadHash); err == nil {
		t.Fatal("坏 btih 不应通过磁力校验")
	}
	if _, _, err := validateMagnet(btMagnetNoHash); err == nil {
		t.Fatal("缺 xt 不应通过磁力校验")
	}
	// 名字兜底: dn 空 → bt-<hash8>
	if got := btNameFromMagnet("magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567"); got != "bt-01234567" {
		t.Fatalf("无 dn 名字兜底错误: %q", got)
	}
}

// TestBT_StartMagnet_TaskLifecycle: 创建 → down 态 (任务先行) → 元数据
// 超时 error 态 → 清单往返恢复 paused (magnet 带回)。全程不真连 swarm。
func TestBT_StartMagnet_TaskLifecycle(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	defer btTestMute(1500 * time.Millisecond)() // 留出"down 态"断言窗口
	dir := tmpDir(t)

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	defer m.CloseBT()
	_ = m.SetAutoRetryMax(-1) // 关自动重试 (超时后停在 error 态, 时序可控)

	id, err := m.StartMagnet(btMagnetV1Hex, "", dir, 8)
	if err != nil {
		t.Fatalf("StartMagnet: %v", err)
	}
	// 任务先行: 立即出现在列表 (down 或直接因超时转 error 都算"已入列")
	st := waitStatus(t, m, id, "down", "error", "paused")
	if st.Status == "" {
		t.Fatal("任务未入列")
	}
	if st.Proto != "BT/磁力" {
		t.Fatalf("proto 标签错误: %q", st.Proto)
	}
	tk := m.task(id)
	if tk == nil {
		t.Fatal("任务对象缺失")
	}
	tk.mu.Lock()
	bt, magnet, chunks := tk.bt, tk.magnet, len(tk.chunks)
	tk.mu.Unlock()
	if !bt {
		t.Fatal("任务未标记 bt=true")
	}
	if magnet != btMagnetV1Hex {
		t.Fatalf("magnet 未登记: %q", magnet)
	}
	if chunks != 1 {
		t.Fatalf("BT 任务应有 1 个占位段, 实际 %d", chunks)
	}
	// 名字: dn 参数带回
	if st.Name != "test-file.zip" {
		t.Fatalf("任务名应取 dn 参数: %q", st.Name)
	}
	// 同磁力进行中去重 (ActiveTaskByURL 语义与直链一致)
	if at := m.ActiveTaskByURL(btMagnetV1Hex); !at.Active || at.ID != id {
		t.Fatalf("同磁力去重失效: %+v", at)
	}

	// 元数据超时 → error 态, 文案含"元数据超时"
	st = waitStatus(t, m, id, "error")
	if !strings.Contains(st.Error, "元数据超时") {
		t.Fatalf("超时错误文案不符: %q", st.Error)
	}

	// 清单往返: 新 Manager 恢复 BT 任务 (paused + magnet + proto)
	m2, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	defer m2.CloseBT()
	st2 := waitStatus(t, m2, id, "paused", "done")
	if st2.Status != "paused" {
		t.Fatalf("恢复态应为 paused, 实际 %q", st2.Status)
	}
	if st2.Proto != "BT/磁力" {
		t.Fatalf("恢复后 proto 标签丢失: %q", st2.Proto)
	}
	tk2 := m2.task(id)
	tk2.mu.Lock()
	magnet2, bt2 := tk2.magnet, tk2.bt
	tk2.mu.Unlock()
	if !bt2 || magnet2 != btMagnetV1Hex {
		t.Fatalf("清单往返丢了 BT 语义: bt=%v magnet=%q", bt2, magnet2)
	}
	// 恢复任务点继续 → 重加磁力 (不真连 swarm, 会再次元数据超时)
	m2.Resume(id)
	st3 := waitStatus(t, m2, id, "error")
	if !strings.Contains(st3.Error, "元数据超时") {
		t.Fatalf("恢复后再次超时的文案不符: %q", st3.Error)
	}
}

// TestBT_PauseDuringMetadataWait: 元数据等待期间暂停 → worker 退出
// (paused 态) → 继续复活 (重加磁力)。对齐既有"暂停 = 立即停"语义。
func TestBT_PauseDuringMetadataWait(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	defer btTestMute(30 * time.Second)() // 元数据永远等不到 → 暂停语义可观测
	dir := tmpDir(t)

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	defer m.CloseBT()
	_ = m.SetAutoRetryMax(-1)

	id, err := m.StartMagnet(btMagnetV1B32, "paused-bt", dir, 4)
	if err != nil {
		t.Fatalf("StartMagnet: %v", err)
	}
	waitStatus(t, m, id, "down")
	// 等 worker 把缓存目录建起来 (状态 down 只代表 launch 已跑, worker
	// 的 MkdirAll 可能在几 ms 后) — 否则暂停落得太早, 目录还没建。
	tk := m.task(id)
	tk.mu.Lock()
	cacheDir := btCacheDir(tk.outPath)
	tk.mu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(cacheDir); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := os.Stat(cacheDir); err != nil {
		t.Fatalf("worker 未建缓存目录: %v", err)
	}
	m.Pause(id)
	st := waitStatus(t, m, id, "paused")
	if st.Status != "paused" {
		t.Fatalf("暂停语义失效: %q", st.Status)
	}
	// 缓存目录保留 (暂停 ≠ 清进度 — 续传数据在这里)
	if _, err := os.Stat(cacheDir); err != nil {
		t.Fatalf("暂停后缓存目录丢失: %v", err)
	}
	// 继续 → down (重加磁力, 元数据等待中)
	m.Resume(id)
	waitStatus(t, m, id, "down")
	// 清理: 移除任务 → 缓存目录清掉 (best-effort, 等 worker 收尾)
	tk.mu.Lock()
	outPath := tk.outPath
	tk.mu.Unlock()
	m.Remove(id)
	rmDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(rmDeadline) {
		if _, err := os.Stat(cacheDir); os.IsNotExist(err) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("移除后缓存目录未清理: %s (outPath=%s)", cacheDir, outPath)
}

// TestBT_ManifestDoneRestore: BT done 条目的清单往返 (done 跨重启保留,
// 不重下)。直接构造清单文件 (绕开 swarm)。
func TestBT_ManifestDoneRestore(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	cfgPath := ConfigPath()
	manifest := []manifestEntry{{
		ID: "m901", Name: "done-bt.bin", OutDir: tmpDir(t),
		Conns: 4, Done: true, Size: 12345, SHA: "abcd",
		BT: true, Magnet: btMagnetV1Hex,
	}}
	b, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(filepath.Dir(cfgPath), "afd-client-tasks.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	defer m.CloseBT()
	// 注意不能用 waitStatus("done") — 它等 finished 收尾标志, 而
	// restoredDone 任务从不跑 worker (不会收尾)。直接轮询状态。
	var st TaskView
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, s := range m.States() {
			if s.ID == "m901" {
				st = s
			}
		}
		if st.Status == "done" {
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	if st.Status != "done" {
		t.Fatalf("BT done 恢复失败: %+v", st)
	}
	if st.Size != 12345 || st.Done != 12345 {
		t.Fatalf("done 恢复的 size/done 不符: %d/%d", st.Done, st.Size)
	}
	if st.Proto != "BT/磁力" {
		t.Fatalf("done 恢复 proto 标签丢失: %q", st.Proto)
	}
}

// TestBT_PinEntryEmptySources: 回归 — createTask 的 PinEntry 快照在
// sources 为空 (BT 任务) 时不得越界 panic (v0.37.0 加 len 守卫)。
func TestBT_PinEntryEmptySources(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	defer btTestMute(300 * time.Millisecond)()
	dir := tmpDir(t)

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	defer m.CloseBT()
	_ = m.SetAutoRetryMax(-1)
	_ = m.SetPinEntry(true)
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("PinEntry + 空 sources panic: %v", r)
		}
	}()
	id, err := m.StartMagnet(btMagnetV2, "", dir, 4)
	if err != nil {
		t.Fatalf("StartMagnet (PinEntry 开): %v", err)
	}
	waitStatus(t, m, id, "down", "error")
	if st := m.task(id); st == nil {
		t.Fatal("任务未创建")
	}
}

// TestBT_MultiFileRejected: 多文件种子的明确报错路径 — 手拼双文件 info
// dict, 用其真实 sha1 infohash 构磁力, 测试内注入元数据 (SetInfoBytes 不
// 连网络), btWorker 的单文件守卫应立刻报错。
func TestBT_MultiFileRejected(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	defer btTestMute(10 * time.Second)()
	dir := tmpDir(t)

	// 双文件 info dict (bencode 手拼; 解码不要求键序)
	infoBytes := []byte("d4:name4:dual12:piece lengthi32768e6:pieces20:" + strings.Repeat("x", 20) +
		"5:filesl" +
		"d6:lengthi10e4:pathl5:a.binee" +
		"d6:lengthi20e4:pathl5:b.binee" +
		"ee")
	sum := sha1.Sum(infoBytes)
	magnet := "magnet:?xt=urn:btih:" + hex.EncodeToString(sum[:]) + "&dn=multi"

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	defer m.CloseBT()
	_ = m.SetAutoRetryMax(-1)

	id, err := m.StartMagnet(magnet, "multi", dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, m, id, "down")
	// 向共享 client 注入元数据 (与 btWorker 加的是同一个 torrent —
	// 同 infohash 去重), GotInfo 触发 → Files=2 → 单文件守卫报错。
	cl, err := m.getBTClient()
	if err != nil {
		t.Fatal(err)
	}
	tr, err := cl.AddMagnet(magnet)
	if err != nil {
		t.Fatalf("AddMagnet: %v", err)
	}
	if err := tr.SetInfoBytes(infoBytes); err != nil {
		t.Fatalf("SetInfoBytes: %v", err)
	}
	st := waitStatus(t, m, id, "error")
	if !strings.Contains(st.Error, "多文件种子暂不支持") {
		t.Fatalf("多文件种子应明确报错: %q", st.Error)
	}
}
