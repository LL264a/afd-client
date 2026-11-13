package engine

// v351_test.go — v0.35.1 回归: 真机 GUI 扫描发现的两处恢复缺陷。
//
//  1. 探测定型后必须立刻落断点状态 —— 否则"首段完成前"崩溃, 状态文件仍是
//     创建时的 {size:0, chunks:[]}, 重启恢复按"大小未知"降级成**单流**
//     (分段续传信息全丢, 整文件重下)。
//  2. 清单里记录未完成任务的真实 size —— 状态文件缺失/损坏时据此重建段表,
//     不再降级单流。

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestV351_ProbingFinalizeSavesState: 探测刚定型 (首段未完成) 时, 状态文件
// 就应带真实 size 与段表 —— 崩溃重启后仍按分段续传, 不降级单流。
func TestV351_ProbingFinalizeSavesState(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 8<<20) // 8MB → 4 段 (2MB/段)
	srv := httptest.NewServer(&slowRangeServer{payload: payload, delay: 300 * time.Millisecond})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	dir := tmpDir(t)
	_ = m.SetDownloadDir(dir)
	id, err := m.StartURL(srv.URL+"/big.bin", dir, 1)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	// 等探测定型 (任务进入 down), 但**首段还没完成** (慢速服务器)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		tv := findTask(m.States(), id)
		if tv != nil && tv.Status == "down" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// 状态文件此刻就应有真实 size 与段表 (v0.35.1 修复点)
	st := loadState(filepath.Join(dir, "big.bin"))
	if st.Size != int64(len(payload)) {
		t.Fatalf("定型后状态文件 size = %d, 期望 %d (首段未完成时也该落盘)", st.Size, len(payload))
	}
	if len(st.Chunks) == 0 {
		t.Fatal("定型后状态文件应有段表 (否则崩溃恢复降级单流重下整个文件)")
	}
	// 清单里也应记真实 size (未完成任务)
	mb, _ := os.ReadFile(m.manifestPath)
	var entries []manifestEntry
	if err := json.Unmarshal(mb, &entries); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.ID == id {
			found = true
			if e.Size != int64(len(payload)) {
				t.Fatalf("清单 size = %d, 期望 %d", e.Size, len(payload))
			}
		}
	}
	if !found {
		t.Fatal("清单里应有该任务")
	}
}

// TestV351_RestoreUsesManifestSize: 状态文件缺失, 但清单有 size → 恢复出
// 分段任务 (段表按清单段长重建), 不降级单流。
func TestV351_RestoreUsesManifestSize(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	m0, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	dir := m0.DownloadDir()
	manifest := `[{"id":"ms01","name":"r.bin","out_dir":"` + strings.ReplaceAll(dir, "\\", "\\\\") +
		`","conns":2,"chunk_size":2097152,"size":4194304,"sources":[{"url":"http://x/r.bin","label":"X","kind":"url"}]}]`
	if err := os.WriteFile(m0.manifestPath, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	tv := findTask(m.States(), "ms01")
	if tv == nil {
		t.Fatal("任务应恢复")
	}
	if tv.Size != 4194304 {
		t.Fatalf("size = %d, 期望 4194304 (清单兜底)", tv.Size)
	}
	if tv.Proto == "单流下载" {
		t.Fatal("状态文件缺失但清单有 size → 不应降级单流")
	}
}

// TestV351_RemoveExRespectsExplicitChoice: 删除时**用户勾选**决定删不删
// 文件 —— 引擎不替用户做主 (done 与未完成一视同仁, IDM 同款; 安全默认放
// 在前端勾选框)。v0.35.2 曾让引擎强制"done 保文件", 与用户显式勾选冲突
// (E2E 旅程⑧ 期望"删除后文件一起消失") → 撤销。
func TestV351_RemoveExRespectsExplicitChoice(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := []byte("done-file-content")
	srv := httptest.NewServer(&slowRangeServer{payload: payload, delay: 5 * time.Millisecond})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	dir := tmpDir(t)
	_ = m.SetDownloadDir(dir)
	id, err := m.StartURL(srv.URL+"/keep.bin", dir, 1)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	st := waitTask(t, m, id, 30*time.Second)
	if st.Status != "done" {
		t.Fatalf("任务未完成: %+v", st)
	}
	outPath := filepath.Join(dir, "keep.bin")

	// ① 用户**不勾** (deleteFile=false) → 只删记录, 文件保留
	if err := m.RemoveEx(id, false); err != nil {
		t.Fatalf("RemoveEx: %v", err)
	}
	if _, err := os.Stat(outPath); err != nil {
		t.Fatalf("未勾选时成品应保留: %v", err)
	}
	if findTask(m.States(), id) != nil {
		t.Fatal("任务记录应已移除")
	}

	// ② 用户**显式勾选** (deleteFile=true) → 文件一并删 (IDM 同款)
	id2, err := m.StartURL(srv.URL+"/keep2.bin", dir, 1)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	st2 := waitTask(t, m, id2, 30*time.Second)
	if st2.Status != "done" {
		t.Fatalf("任务未完成: %+v", st2)
	}
	out2 := filepath.Join(dir, "keep2.bin")
	if err := m.RemoveEx(id2, true); err != nil {
		t.Fatalf("RemoveEx(true): %v", err)
	}
	if _, err := os.Stat(out2); !os.IsNotExist(err) {
		t.Fatalf("显式勾选时文件应被删除, got %v", err)
	}
}

// TestV351_ExtractURLsKeepsFtpAndMagnet: 提取器认 ftp:// (引擎有完整 FTP
// 客户端, 此前只认 https?:// → 复制 FTP 链接静默丢弃); magnet 也提取出来
// (只为让前端明确提示"暂不支持", 不再静默)。
func TestV351_ExtractURLsKeepsFtpAndMagnet(t *testing.T) {
	urls := ExtractURLs("ftp://u:p@files.example.com/pub/x.iso")
	if len(urls) != 1 || !strings.HasPrefix(urls[0], "ftp://") {
		t.Fatalf("应提取 ftp:// 链接, got %v", urls)
	}
	m := ExtractURLs("magnet:?xt=urn:btih:abcdef0123456789")
	if len(m) != 1 || !strings.HasPrefix(m[0], "magnet:") {
		t.Fatalf("应提取 magnet 链接 (用于明确提示), got %v", m)
	}
	// 顺序: 混合时按文本顺序
	mix := ExtractURLs("http://a.com/1 magnet:?xt=1 ftp://b.com/2")
	if len(mix) != 3 {
		t.Fatalf("混合应提取 3 条, got %v", mix)
	}
	if !strings.HasPrefix(mix[0], "http://") || !strings.HasPrefix(mix[1], "magnet:") || !strings.HasPrefix(mix[2], "ftp://") {
		t.Fatalf("应按文本顺序, got %v", mix)
	}
}

// TestV351_FTPUsesSingleConnection: FTP 源必须单连接 —— FTP 是单源协议,
// 8 个 worker 各发一个 REST 请求并发打同一服务器 (真机实测: 假服务器只
// 接受一个数据连接 → 重试耗尽报错)。段模式保留 (每段一个 REST 偏移,
// 断点续传能力不丢)。
func TestV351_FTPUsesSingleConnection(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	f := startFakeFTPSrv(t, 1<<20, 0)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	dir := tmpDir(t)
	_ = m.SetDownloadDir(dir)
	id, err := m.StartURL("ftp://u:p@"+f.addr()+"/pub/x.bin", dir, 8)
	if err != nil {
		t.Fatalf("StartURL(ftp): %v", err)
	}
	waitStatus(t, m, id, "done")
	tk := m.task(id)
	if tk == nil {
		t.Fatal("任务应在列表")
	}
	tk.mu.Lock()
	conns := tk.conns
	stream := tk.stream
	tk.mu.Unlock()
	if conns != 1 {
		t.Fatalf("FTP 任务 conns = %d, 期望 1 (单源协议不并发)", conns)
	}
	if stream {
		t.Fatal("FTP 应走段模式 (每段一个 REST 偏移, 保留断点续传)")
	}
}

// TestV351_FTPDownloadContentMatches: FTP 端到端 —— 任务跑完后落盘内容
// 必须与源逐字节一致 (假服务器 PASV 时序/数据连接竞态都能被这条抓到:
// 上一版只断言 conns==1, 0 字节的"卡住"照样通过)。
func TestV351_FTPDownloadContentMatches(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	const size = 1 << 20
	f := startFakeFTPSrv(t, size, 0)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	dir := tmpDir(t)
	_ = m.SetDownloadDir(dir)
	id, err := m.StartURL("ftp://u:p@"+f.addr()+"/pub/x.bin", dir, 8)
	if err != nil {
		t.Fatalf("StartURL(ftp): %v", err)
	}
	st := waitTask(t, m, id, 60*time.Second)
	if st.Status != "done" {
		t.Fatalf("任务未完成: %+v", st)
	}
	got, err := os.ReadFile(filepath.Join(dir, "x.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != size {
		t.Fatalf("落盘 %d 字节, 期望 %d (FTP 数据没送到位)", len(got), size)
	}
	want := make([]byte, size)
	for i := range want {
		want[i] = byte((i*7 + 13) & 0xff)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("FTP 下载内容与源不一致")
	}
}
