package engine

// v351_test.go — v0.35.1 回归: 真机 GUI 扫描发现的两处恢复缺陷。
//
//  1. 探测定型后必须立刻落断点状态 —— 否则"首段完成前"崩溃, 状态文件仍是
//     创建时的 {size:0, chunks:[]}, 重启恢复按"大小未知"降级成**单流**
//     (分段续传信息全丢, 整文件重下)。
//  2. 清单里记录未完成任务的真实 size —— 状态文件缺失/损坏时据此重建段表,
//     不再降级单流。

import (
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
