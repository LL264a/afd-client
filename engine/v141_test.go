package engine

// v141_test.go — v0.14.1 回归: 文件库合并"仅本地"文件 (服务器没有但本地有)。

import (
	"crypto/rand"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestV141_MergeLocalOnly(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 1<<20)
	rand.Read(payload)
	srv := httptest.NewServer(&cdServer{payload: payload})
	defer srv.Close()

	m, _ := NewManager()
	outDir := tmpDir(t)
	// 显式设下载目录 = outDir (mergeLocalOnly 扫的是 m.DownloadDir())
	if err := m.SetDownloadDir(outDir); err != nil {
		t.Fatal(err)
	}
	// 直链下载 → relPath 为空, 文件落在下载目录
	id, err := m.startMulti("", "only-local.bin", []Source{
		{URL: srv.URL + "/y.bin", Label: "srv", Kind: "url"},
	}, outDir, 2, "", nil, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if st := waitTask(t, m, id, 30*time.Second); st.Status != "done" {
		t.Fatalf("状态=%q", st.Status)
	}
	// 确认真实落盘位置 = m.DownloadDir()
	if _, err := os.Stat(filepath.Join(m.DownloadDir(), "only-local.bin")); err != nil {
		t.Fatalf("文件不在下载目录: %v", err)
	}

	// 服务器列表为空 (该文件服务器侧已删/直链不经过服务器) → LocalEntries 收录它
	entries := []LibraryEntry{} // 模拟 /api/files 返回 []
	locals := m.mergeLocalOnly(entries, "")
	if len(locals) != 1 {
		t.Fatalf("LocalEntries %d 条, 期望 1 (only-local.bin)", len(locals))
	}
	e := locals[0]
	if !e.LocalOnly || !e.Downloaded {
		t.Fatalf("未标 LocalOnly/Downloaded: %+v", e)
	}
	if e.Name != "only-local.bin" || e.LocalPath == "" {
		t.Fatalf("字段不符: %+v", e)
	}

	// 服务器列表已有同名条目 → 不进 LocalEntries (在服务器组内标注)
	known := []LibraryEntry{{Name: "only-local.bin", Path: "only-local.bin", Size: int64(len(payload))}}
	locals2 := m.mergeLocalOnly(known, "")
	if len(locals2) != 0 {
		t.Fatalf("服务器已有条目不应重复出现在本地层: %d 条", len(locals2))
	}

	// 子目录浏览: 只收该层级的本地文件
	locals3 := m.mergeLocalOnly([]LibraryEntry{}, "subdir")
	if len(locals3) != 0 {
		t.Fatalf("子目录不应收到根的本地文件: %d 条", len(locals3))
	}
}
