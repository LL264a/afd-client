//go:build !windows

package engine

// updater_other.go — 非 Windows 无「替换正在运行的 exe」这回事, 跳过。

// PendingUpdatePath: 非 Windows 无待安装更新。
func PendingUpdatePath() string { return "" }

// InstallPendingUpdate: 非 Windows 直接返回 false。
func InstallPendingUpdate() (bool, error) { return false, nil }

// StartUpdateInstaller: 非 Windows 不支持。
func StartUpdateInstaller() (bool, error) { return false, nil }

// CleanupStaleBackup: 非 Windows 无升级备份。
func CleanupStaleBackup() {}

// RunUpdateHelper: 非 Windows 不支持。
func RunUpdateHelper(args []string) int { return 2 }
