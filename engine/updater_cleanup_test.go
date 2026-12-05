package engine

// updater_cleanup_test.go — 陈旧升级备份 (.old) 的清理 (仅 Windows)。
//
// v0.37.9 的教训: 只在替换器里删备份是不够的 —— 执行替换的是**旧版客户端
// 自己**, 新版里的清理逻辑没参与那次替换。所以清理必须放在「客户端启动时」,
// 不管 .old 是谁留下的都能收拾掉。

import (
	"os"
	"path/filepath"
	"testing"
)

// CleanupStaleBackup: 客户端启动时删掉同目录的 .old。
func TestCleanupStaleBackup(t *testing.T) {
	dir := t.TempDir()
	backup := filepath.Join(dir, "afd-client.exe.old")
	if err := os.WriteFile(backup, []byte("OLD-VERSION"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 模拟: 客户端自己在别的目录跑, 但 .old 在它旁边 —— 直接测删除行为
	// (CleanupStaleBackup 用 os.Executable 定位, 所以这里测底层 removeStaleBackup)
	if err := removeStaleBackup(backup); err != nil {
		t.Fatalf("清理陈旧备份应成功: %v", err)
	}
	if _, err := os.Stat(backup); err == nil {
		t.Error(".old 应被删除")
	}
}

// 没有 .old 时不应报错。
func TestCleanupStaleBackupAbsent(t *testing.T) {
	dir := t.TempDir()
	if err := removeStaleBackup(filepath.Join(dir, "afd-client.exe.old")); err != nil {
		t.Fatalf("没有 .old 时不应报错: %v", err)
	}
}
