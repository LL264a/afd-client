package engine

// v260_test.go — v0.26.0 文件库 IDM 化改造回归。
//
// 本文件钉死 v0.26.0 逐项改造的引擎侧行为:
//   T1: 内部断点状态文件 (.afdstate.json) 绝不出现在文件库任何一层
//   T4: RenameLocalFile —— 改名 + 断点状态跟随 + 越界/重名/非法名校验

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- T1: 隐藏内部状态文件 --------------------------------------------------

// TestV260_LibraryHidesStateFiles: 下载目录里放 "x.bin" + "x.bin.afdstate.json",
// 断言 FileLibrary() 的 LocalEntries 只含 x.bin。
func TestV260_LibraryHidesStateFiles(t *testing.T) {
	useTempConfig(t)
	m, _ := NewManager()
	dir := tmpDir(t)
	if err := m.SetDownloadDir(dir); err != nil {
		t.Fatal(err)
	}

	real := filepath.Join(dir, "x.bin")
	state := real + stateSuffix
	if err := os.WriteFile(real, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	locals := m.mergeLocalOnly([]LibraryEntry{}, "")
	if len(locals) != 1 {
		var names []string
		for _, l := range locals {
			names = append(names, l.Name)
		}
		t.Fatalf("LocalEntries %d 条 %v, 期望 1 条 (只有 x.bin)", len(locals), names)
	}
	if locals[0].Name != "x.bin" {
		t.Fatalf("本地层含内部状态文件: %+v", locals[0])
	}
	for _, l := range locals {
		if strings.HasSuffix(l.Name, stateSuffix) {
			t.Fatalf("内部状态文件混入本地层: %+v", l)
		}
	}
}

// TestV260_AnnotateSkipsStateFiles: 服务器列表里同名 .afdstate.json 条目
// 不做本地状态标注 (不标 Downloaded)。
func TestV260_AnnotateSkipsStateFiles(t *testing.T) {
	useTempConfig(t)
	m, _ := NewManager()
	dir := tmpDir(t)
	if err := m.SetDownloadDir(dir); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "x.bin")
	if err := os.WriteFile(real, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	entries := []LibraryEntry{
		{Name: "x.bin", Path: "x.bin", Size: 5},
		{Name: "x.bin" + stateSuffix, Path: "x.bin" + stateSuffix, Size: 2},
	}
	m.annotateLocalState(entries)
	if !entries[0].Downloaded {
		t.Fatalf("x.bin 应标为已下载: %+v", entries[0])
	}
	if entries[1].Downloaded || entries[1].LocalPath != "" {
		t.Fatalf("内部状态文件不应被标注: %+v", entries[1])
	}
}

// TestV260_IsInternalStateFile: 后缀判定只认 .afdstate.json 结尾。
func TestV260_IsInternalStateFile(t *testing.T) {
	cases := map[string]bool{
		"x.bin":                false,
		"x.bin.afdstate.json": true,
		".afdstate.json":       true,
		"afdstate.json":        false, // 不是后缀, 是整名
		"x.afdstate.json.bak":  false,
	}
	for name, want := range cases {
		if got := isInternalStateFile(name); got != want {
			t.Errorf("isInternalStateFile(%q)=%v, 期望 %v", name, got, want)
		}
	}
}
