package engine

// v131_test.go — v0.13.1 回归: 文件库本地状态感知 + IDM 式任务信息。

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestV131_AnnotateLocalState(t *testing.T) {
	useTempConfig(t)
	m, _ := NewManager()
	outDir := tmpDir(t)

	// ① 进行中任务: relPath 匹配 → TaskID/TaskStatus/TaskPct
	t1 := m.newTask("t1", "a.iso", "docs/a.iso", filepath.Join(outDir, "a.iso"), 2, nil, 100, nil)
	t1.doneBytes.Store(25)
	// ⑤ 失败任务 / ⑥ 暂停任务
	terr := m.newTask("terr", "e.bin", "e.bin", filepath.Join(outDir, "e.bin"), 2, nil, 50, nil)
	terr.errStr = "测试失败"
	tpau := m.newTask("tpau", "p.bin", "p.bin", filepath.Join(outDir, "p.bin"), 2, nil, 60, nil)
	tpau.paused = true
	m.mu.Lock()
	m.tasks["t1"] = t1
	m.order = append(m.order, "t1")
	m.tasks["terr"] = terr
	m.order = append(m.order, "terr")
	m.tasks["tpau"] = tpau
	m.order = append(m.order, "tpau")
	m.mu.Unlock()

	// ② 磁盘命中: 下载目录同名同大小
	diskFile := filepath.Join(m.DownloadDir(), "c.bin")
	if err := os.WriteFile(diskFile, make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(diskFile)
	// b.zip 也落到下载目录 (磁盘命中路径)
	bFile := filepath.Join(m.DownloadDir(), "b.zip")
	if err := os.WriteFile(bFile, make([]byte, 200), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(bFile)

	entries := []LibraryEntry{
		{Name: "a.iso", Path: "docs/a.iso", Size: 100},
		{Name: "b.zip", Path: "b.zip", Size: 200},
		{Name: "c.bin", Path: "c.bin", Size: 100},
		{Name: "d.bin", Path: "d.bin", Size: 999},
		{Name: "dir", Path: "dir", IsDir: true},
		{Name: "e.bin", Path: "e.bin", Size: 50}, // 失败任务标注 (v0.13.2)
		{Name: "p.bin", Path: "p.bin", Size: 60}, // 暂停任务标注 (v0.13.2)
	}
	m.annotateLocalState(entries)

	if entries[0].TaskID != "t1" || entries[0].TaskStatus != "down" {
		t.Fatalf("进行中未识别: %+v", entries[0])
	}
	if entries[0].TaskPct < 24 || entries[0].TaskPct > 26 {
		t.Fatalf("进度不符: %v", entries[0].TaskPct)
	}
	if !entries[1].Downloaded || entries[1].LocalPath != bFile {
		t.Fatalf("磁盘命中失败 (b.zip): %+v", entries[1])
	}
	if !entries[2].Downloaded || entries[2].LocalPath != diskFile {
		t.Fatalf("磁盘命中失败: %+v", entries[2])
	}
	if entries[3].Downloaded || entries[3].TaskID != "" {
		t.Fatalf("无关条目被误标: %+v", entries[3])
	}
	if entries[4].Downloaded || entries[4].TaskID != "" {
		t.Fatalf("目录不应参与标注: %+v", entries[4])
	}
	// ⑤ 失败任务 → 下载失败 (重新下载的来源); ⑥ 暂停任务 → 已暂停
	if entries[5].TaskID != "terr" || entries[5].TaskStatus != "error" {
		t.Fatalf("失败任务未标注: %+v", entries[5])
	}
	if entries[6].TaskID != "tpau" || entries[6].TaskStatus != "paused" {
		t.Fatalf("暂停任务未标注: %+v", entries[6])
	}
}

func TestV131_QueuePosAndElapsed(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 4<<20)
	slow := &cdServer{payload: payload, delay: 1200 * time.Millisecond} // 慢抓取: 下载中窗口足够长, 可观察已用/平均
	srv := httptest.NewServer(slow)
	defer srv.Close()

	m, _ := NewManager()
	if err := m.SetMaxConcurrent(1); err != nil {
		t.Fatal(err)
	}
	if err := m.SetChunkMB(1); err != nil {
		t.Fatal(err)
	}
	outDir := tmpDir(t)
	id1, err := m.StartURL(srv.URL+"/1.bin", outDir, 4)
	if err != nil {
		t.Fatal(err)
	}
	id2, err := m.StartURL(srv.URL+"/2.bin", outDir, 4)
	if err != nil {
		t.Fatal(err)
	}
	// 等 1 号下载中且 已用≥1s + 平均速度>0 (有分段落盘), 2 号排队
	deadline := time.Now().Add(20 * time.Second)
	var s1, s2 *TaskView
	for time.Now().Before(deadline) {
		s1 = findTask(m.States(), id1)
		s2 = findTask(m.States(), id2)
		if s1 != nil && s2 != nil && s1.Status == "down" && s2.Status == "queued" && s1.ElapsedSec >= 1 && s1.AvgSpeed > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if s1 == nil || s2 == nil || s1.Status != "down" || s2.Status != "queued" {
		t.Fatalf("状态未就绪: s1=%v s2=%v", s1, s2)
	}
	if s2.QueuePos != 1 {
		t.Fatalf("排队位次 = %d, 期望 1", s2.QueuePos)
	}
	if s1.ElapsedSec < 1 {
		t.Fatalf("下载中 ElapsedSec=%d, 期望 ≥1", s1.ElapsedSec)
	}
	if s1.AvgSpeed <= 0 {
		t.Fatalf("平均速度未计算: %v", s1.AvgSpeed)
	}
	waitTask(t, m, id1, 60*time.Second)
	waitTask(t, m, id2, 60*time.Second)
}
