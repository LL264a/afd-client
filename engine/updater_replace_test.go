package engine

// updater_replace_test.go — 替换器文件替换逻辑的回归测试 (仅 Windows)。
//
// 这段逻辑出错 = 用户升级失败或丢文件, 且只在真实升级时才暴露, 所以要有测试兜着。

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 替换成功: exe 变成新版内容, .new 消失, 备份最终被清理。
func TestReplaceExecutable_Success(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "afd-client.exe")
	newExe := exe + ".new"
	if err := os.WriteFile(exe, []byte("OLD-VERSION"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newExe, []byte("NEW-VERSION"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := replaceExecutable(exe, newExe); err != nil {
		t.Fatalf("替换应成功: %v", err)
	}
	got, _ := os.ReadFile(exe)
	if string(got) != "NEW-VERSION" {
		t.Errorf("exe 内容不对: %q", string(got))
	}
	if _, err := os.Stat(newExe); err == nil {
		t.Error(".new 应已被移走 (改名上位)")
	}
	// v0.37.9: 备份必须被清理 —— 原来只写了句注释说"下次启动由客户端清理",
	// 但客户端没这逻辑, 每升级一次留一个 26MB 的 .old 永久累积
	backup := exe + ".old"
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(backup); err != nil {
			return // 已清理 ✓
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Error("备份 .old 没有被清理 —— 会永久累积")
}

// 替换失败 (新版不存在): 应回滚, 旧 exe 完好无损。
func TestReplaceExecutable_RollbackOnFailure(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "afd-client.exe")
	if err := os.WriteFile(exe, []byte("OLD-VERSION"), 0o644); err != nil {
		t.Fatal(err)
	}
	// newExe 故意不存在 → Rename 失败 → 应回滚
	err := replaceExecutable(exe, exe+".nonexistent")
	if err == nil {
		t.Fatal("新版不存在时替换应失败")
	}
	got, rerr := os.ReadFile(exe)
	if rerr != nil {
		t.Fatalf("回滚后旧 exe 应还在: %v", rerr)
	}
	if string(got) != "OLD-VERSION" {
		t.Errorf("回滚后内容不对: %q", string(got))
	}
}
