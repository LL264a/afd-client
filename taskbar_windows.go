//go:build windows

package main

// taskbar_windows.go — Windows 任务栏图标进度条 (ITaskbarList3)。
//
// 下载中绿色进度 / 仅排队不定态 / 空闲清除 —— Win10/11 标配 (IDM/Chrome 同款),
// "用不着但必须有"的门面项。go-ole 负责 COM 引导 (CoInitialize/CreateInstance/
// QueryInterface), 方法调用走原始 vtable (ITaskbarList3 不是 dispatch 接口)。
//
// vtable 顺序 = 继承链: IUnknown(0-2) → ITaskbarList(3-7: HrInit/AddTab/
// DeleteTab/ActivateTab/SetActiveAlt) → ITaskbarList3(8: SetProgressValue,
// 9: SetProgressState, ...) —— 与微软文档一致。

import (
	"sync"
	"syscall"
	"unsafe"

	ole "github.com/go-ole/go-ole"
)

const (
	clsidTaskbarList   = "{56FDF344-FD6D-11d0-958A-006097C9A090}"
	iidITaskbarList3   = "{EA1AFB91-9E28-4B86-90E6-9E9A8F0DDEDD}"
	winTitleAFD        = "AFD 客户端"
	tbpfNoProgress     = 0x0
	tbpfIndeterminate  = 0x1
	tbpfNormal         = 0x2
	tbpfPaused         = 0x8
)

var (
	moduser32TB  = syscall.NewLazyDLL("user32.dll")
	procFindWindowW = moduser32TB.NewProc("FindWindowW")
)

// iTaskbarList3Vtbl: 与微软 ITaskbarList3 接口布局一致 (仅列出用到的)。
type iTaskbarList3Vtbl struct {
	queryInterface    uintptr
	addRef            uintptr
	release           uintptr
	hrInit            uintptr
	addTab            uintptr
	deleteTab         uintptr
	activateTab       uintptr
	setActiveAlt      uintptr
	setProgressValue  uintptr // 8
	setProgressState  uintptr // 9
}

type iTaskbarList3 struct {
	vtbl *iTaskbarList3Vtbl
}

var (
	tbMu          sync.Mutex
	tbInited      bool
	tbItf         *iTaskbarList3
	tbHwnd        uintptr
	tbLastState   = -1 // 上次状态 (避免每 2s 重复设状态)
	tbLastPct     = -1
)

// initTaskbar: COM 引导 + 拿 ITaskbarList3 (进程生命周期内复用)。
// 失败 (老系统/异常) 静默降级 —— 进度条是纯增益。
func initTaskbar() bool {
	tbMu.Lock()
	defer tbMu.Unlock()
	if tbInited {
		return tbItf != nil
	}
	tbInited = true
	_ = ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED) // 已初始化的报错照常往下走
	clsid, err := ole.CLSIDFromString(clsidTaskbarList)
	if err != nil {
		return false
	}
	iid, err := ole.CLSIDFromString(iidITaskbarList3)
	if err != nil {
		return false
	}
	itf, err := ole.CreateInstance(clsid, iid)
	if err != nil || itf == nil {
		return false
	}
	// 返回的 *IUnknown.lpVtbl 就是 ITaskbarList3 真实 vtable
	tbItf = (*iTaskbarList3)(unsafe.Pointer(itf))
	// HrInit (vtable 3) 必须先调
	hr, _, _ := syscall.SyscallN(tbItf.vtbl.hrInit, uintptr(unsafe.Pointer(tbItf)))
	return hr == 0 // S_OK
}

// setTaskbarProgress: 聚合进度写入任务栏 (done/total 字节; state 见常量)。
func setTaskbarProgress(done, total uint64, state uint32) {
	tbMu.Lock()
	defer tbMu.Unlock()
	if tbItf == nil {
		return
	}
	hwnd := tbFindHwndLocked()
	if hwnd == 0 {
		return
	}
	// 状态变化才写状态; 进度按百分比变化才写 (任务栏自身也有节流, 但省一手)
	if uint32(tbLastState) != state {
		syscall.SyscallN(tbItf.vtbl.setProgressState, uintptr(unsafe.Pointer(tbItf)), hwnd, uintptr(state))
		tbLastState = int(state)
	}
	if state == tbpfNormal && total > 0 {
		pct := int(done * 100 / total)
		if pct != tbLastPct {
			syscall.SyscallN(tbItf.vtbl.setProgressValue,
				uintptr(unsafe.Pointer(tbItf)), hwnd, uintptr(done), uintptr(total))
			tbLastPct = pct
		}
	}
}

func tbFindHwndLocked() uintptr {
	if tbHwnd != 0 {
		// 窗口还活着就不重查 (FindWindow 便宜, 但校验句柄有效性更麻烦)
		return tbHwnd
	}
	title, err := syscall.UTF16PtrFromString(winTitleAFD)
	if err != nil {
		return 0
	}
	h, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(title)))
	if h != 0 {
		tbHwnd = h
	}
	return tbHwnd
}

// taskbarTick: 托盘状态循环里每个 tick 调用一次 (done/total 聚合在调用方)。
func taskbarTick(anyDown, anyQueued, anyPaused bool, done, total uint64) {
	if !initTaskbar() {
		return
	}
	switch {
	case anyDown:
		if total > 0 {
			setTaskbarProgress(done, total, tbpfNormal)
		} else {
			setTaskbarProgress(0, 0, tbpfIndeterminate)
		}
	case anyQueued:
		setTaskbarProgress(0, 0, tbpfIndeterminate)
	case anyPaused:
		setTaskbarProgress(0, 0, tbpfPaused)
	default:
		setTaskbarProgress(0, 0, tbpfNoProgress)
	}
}
