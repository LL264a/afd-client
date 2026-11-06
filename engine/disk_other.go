//go:build !windows

package engine

// disk_other.go — 非 Windows 不做磁盘预检 (返回 -1, 调用方跳过)。

// DiskFree: 剩余字节数 (-1 = 未知)。
func DiskFree(path string) int64 { return -1 }
