//go:build windows

package main

// afdproto_windows.go — afd:// URL 协议运行时注册 (HKCU, 纯标准库 syscall)。
//
// 注册表结构 (每用户, 无需管理员权限; 每次启动幂等重写 = exe 换路径自愈):
//
//	HKCU\Software\Classes\afd
//	  (默认)         = "URL:AFD 下载协议"
//	  "URL Protocol" = ""                        ← 协议处理器标记 (空串 REG_SZ)
//	HKCU\Software\Classes\afd\shell\open\command
//	  (默认)         = "\"<当前exe路径>\" \"%1\""
//
// 浏览器/其它程序触发 afd:// → Windows 用该 command 启动 exe, 整条 URL 作为
// 单个 argv 传入 (引号包裹) → cli.go parseCliArgs 的 afd:// 分支转 CLIRequest。
//
// 与安装包 [Registry] 段 / build/installer/afd-protocol.reg 写的是同一批键:
// 三处幂等互覆盖, 谁后写听谁的 (值相同, 无冲突)。注册失败静默 —— 最坏只是
// 协议唤起不可用, 绝不影响启动。

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	modadvapi32         = syscall.NewLazyDLL("advapi32.dll")
	procRegCreateKeyExW = modadvapi32.NewProc("RegCreateKeyExW")
	procRegSetValueExW  = modadvapi32.NewProc("RegSetValueExW")
	procRegCloseKey     = modadvapi32.NewProc("RegCloseKey")
)

// Win32 常量 (winnt.h): 写 HKCU 够用的最小集
const (
	afdHkeyCurrentUser = 0x80000001 // HKEY_CURRENT_USER
	afdRegOptionNV     = 0x00000000 // REG_OPTION_NON_VOLATILE
	afdKeyWrite        = 0x00020006 // KEY_WRITE = STANDARD_RIGHTS_WRITE | KEY_SET_VALUE | KEY_CREATE_SUB_KEY
	afdRegSz           = 0x00000001 // REG_SZ
)

// registerAfdProtocol: 幂等注册 afd:// 协议 (每次启动重写)。任一步失败即
// 返回错误, 调用方 (app.startup) 静默忽略。
func registerAfdProtocol() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// 协议根键: 友好名 (默认值) + "URL Protocol" 空串标记
	if err := afdRegSetValue(`Software\Classes\afd`, "", "URL:AFD 下载协议"); err != nil {
		return err
	}
	if err := afdRegSetValue(`Software\Classes\afd`, "URL Protocol", ""); err != nil {
		return err
	}
	// 启动命令: 整条 URL 以带引号的单个参数传入 ("%1")
	return afdRegSetValue(`Software\Classes\afd\shell\open\command`, "", `"`+exe+`" "%1"`)
}

// afdRegSetValue: 在 HKCU 下创建/打开 subKey 并写一个 REG_SZ 值
// (name 为空串 = 写键默认值)。RegCreateKeyExW 幂等: 已存在即打开。
func afdRegSetValue(subKey, name, value string) error {
	subPtr, err := syscall.UTF16PtrFromString(subKey)
	if err != nil {
		return err
	}
	var h syscall.Handle
	r1, _, _ := procRegCreateKeyExW.Call(
		uintptr(afdHkeyCurrentUser),
		uintptr(unsafe.Pointer(subPtr)),
		0,                       // Reserved
		0,                       // lpClass = NULL
		uintptr(afdRegOptionNV), // REG_OPTION_NON_VOLATILE
		uintptr(afdKeyWrite),    // KEY_WRITE
		0,                       // SECURITY_ATTRIBUTES = NULL
		uintptr(unsafe.Pointer(&h)),
		0, // lpdwDisposition = NULL (不关心新建还是已存在)
	)
	if r1 != 0 {
		return syscall.Errno(r1)
	}
	defer procRegCloseKey.Call(uintptr(h))

	// UTF16FromString 含 NUL 终止符, 且拒绝内嵌 NUL (防截断写坏值)
	data, err := syscall.UTF16FromString(value)
	if err != nil {
		return err
	}
	var namePtr uintptr
	if name != "" {
		p, err := syscall.UTF16PtrFromString(name)
		if err != nil {
			return err
		}
		namePtr = uintptr(unsafe.Pointer(p))
	}
	r1, _, _ = procRegSetValueExW.Call(
		uintptr(h),
		namePtr, // NULL = 写默认值
		0,       // Reserved
		uintptr(afdRegSz),
		uintptr(unsafe.Pointer(&data[0])),
		uintptr(len(data))*2, // cbData: 字节数 (含 NUL)
	)
	if r1 != 0 {
		return syscall.Errno(r1)
	}
	return nil
}
