//go:build windows

package engine

// updater_windows.go — 自动升级: 把已验签的新版 exe 换到正在运行的位置。
//
// Windows 不允许覆盖正在运行的 exe, 所以替换必须发生在进程退出之后。
// 做法: 下载验签好的新版放在 <exe>.new, 客户端退出时启动一个独立的小进程
// (本文件编译出的 updater 子命令), 由它等待旧进程退出后完成替换, 再拉起新版。
//
// 之所以不用「用户手动改名」: 那是 v0.24.0 的老做法, 漏一步就等于没升级,
// 而用户根本不知道该改哪个文件 —— 自动升级才是「检查更新」该有的样子。

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// updateMarker: 待安装的新版本文件名 (放在 exe 同目录)。
const updateMarker = ".new"

// PendingUpdatePath: 待安装的新版 exe 路径 (不存在返回 "")。
func PendingUpdatePath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	p := exe + updateMarker
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

// InstallPendingUpdate: 若存在已验签的新版, 启动替换器并退出当前进程。
//
// 替换器 (本 exe 以 -update-helper 模式自启动) 会:
//  1. 等旧进程退出
//  2. 把 <exe>.new 改名为 <exe> (先备份旧的, 万一失败可回滚)
//  3. 重新拉起客户端
//
// 返回 true 表示「已启动替换器, 调用方应立即退出」。
func InstallPendingUpdate() (bool, error) {
	installed, err := StartUpdateInstaller()
	if err != nil {
		return false, err
	}
	return installed, nil
}

// StartUpdateInstaller: 启动替换器进程 (不退出调用方)。
//
// 替换前再验一次签 —— 文件可能在这期间被换掉; 验不过就删掉不装。
func StartUpdateInstaller() (bool, error) {
	exe, err := os.Executable()
	if err != nil {
		return false, err
	}
	newExe := exe + updateMarker
	if _, err := os.Stat(newExe); err != nil {
		return false, nil // 没有待安装的新版
	}

	// 替换前再验一次签 —— 文件可能在这期间被换掉
	if err := verifyUpdateSignature(newExe); err != nil {
		// 验签不过 → 删掉, 不装
		os.Remove(newExe)
		return false, fmt.Errorf("待安装的新版验签未通过, 已丢弃: %w", err)
	}

	// 启动替换器: 本 exe 以 -update-helper 模式跑, 独立进程, 不受单实例锁影响
	// (单实例锁是运行期才持有的, 替换器不创建窗口也不进 GUI 主循环)
	cmd := exec.Command(exe, "-update-helper", strconv.Itoa(os.Getpid()), exe, newExe)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x00000008, // DETACHED_PROCESS
	}
	if err := cmd.Start(); err != nil {
		os.Remove(newExe)
		return false, fmt.Errorf("启动替换器失败: %w", err)
	}
	// 不 Wait —— 替换器必须比本进程活得久
	return true, nil
}

// RunUpdateHelper: 替换器主流程 (由 -update-helper 参数触发)。
// 独立进程: 等旧 PID 退出 → 备份旧 exe → 替换 → 拉起新版 → 清理备份。
func RunUpdateHelper(args []string) int {
	if len(args) < 3 {
		return 2
	}
	pid, err := strconv.Atoi(args[1])
	if err != nil {
		return 2
	}
	exe, newExe := args[2], args[3]

	// 1) 等旧进程退出 (最多 60s)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	// 旧进程可能还占着文件句柄, 再等一下
	time.Sleep(500 * time.Millisecond)

	// 2) 备份旧 exe (替换失败可回滚)
	backup := exe + ".old"
	os.Remove(backup)
	hadOld := false
	if err := os.Rename(exe, backup); err == nil {
		hadOld = true
	}

	// 3) 新版上位
	if err := os.Rename(newExe, exe); err != nil {
		// 回滚: 把旧的放回去
		if hadOld {
			os.Rename(backup, exe)
		}
		writeUpdateLog("替换失败, 已回滚: " + err.Error())
		return 1
	}
	writeUpdateLog("已替换为新版: " + exe)

	// 4) 拉起新版
	//    用 cmd 启动: Start-Process/直接 exec 都可能因父进程退出而连带被杀,
	//    这里让 cmd /c start 独立拉起, 与本替换器脱离父子关系。
	runDetached(exe)

	// 5) 备份文件等新版启动后再删 (此刻 exe 已被占用, 删不掉也无妨,
	//    下次启动新版时由客户端自己清理)
	_ = backup
	return 0
}

// runDetached: 以独立进程拉起 exe (脱离当前进程树)。
func runDetached(exe string) {
	cmd := exec.Command("cmd", "/c", "start", "", "/b", exe)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x00000008 | 0x00000200, // DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP
	}
	if err := cmd.Start(); err != nil {
		writeUpdateLog("拉起新版失败: " + err.Error())
		return
	}
	go func() { _ = cmd.Wait() }()
}

// processAlive: 进程是否还活着。
func processAlive(pid int) bool {
	// PROCESS_QUERY_LIMITED_INFORMATION (0x1000) —— 只查退出码, 权限最小
	const processQueryLimitedInformation = 0x1000
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
}

// writeUpdateLog: 替换器的日志 (替换器没有 UI, 只能落文件)。
func writeUpdateLog(msg string) {
	dir, err := os.Executable()
	if err != nil {
		return
	}
	p := filepath.Join(filepath.Dir(dir), "afd-update.log")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s\n", time.Now().Format("2006-01-02 15:04:05"), strings.TrimSpace(msg))
}
