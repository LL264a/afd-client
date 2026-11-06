//go:build windows

package engine

// disk_windows.go — 目标盘剩余空间预检 (GetDiskFreeSpaceExW, 纯 syscall)。

import (
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	modkernel32Disk = syscall.NewLazyDLL("kernel32.dll")
	procGetDiskFreeSpaceExW = modkernel32Disk.NewProc("GetDiskFreeSpaceExW")
)

// DiskFree: path 所在卷的剩余字节数 (查不到返回 -1, 调用方跳过检查)。
func DiskFree(path string) int64 {
	abs, err := filepath.Abs(path)
	if err != nil {
		return -1
	}
	vol := filepath.VolumeName(abs)
	if vol == "" {
		return -1
	}
	volUTF16, err := syscall.UTF16PtrFromString(vol + `\`)
	if err != nil {
		return -1
	}
	var free, total, avail uint64
	r1, _, _ := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(volUTF16)),
		uintptr(unsafe.Pointer(&avail)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&free)),
	)
	if r1 == 0 {
		return -1
	}
	return int64(free)
}
