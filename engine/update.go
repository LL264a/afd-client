package engine

// update.go — v0.24.0: 自更新 (gitea release 检查 + 下载)。
//
// 流程: 设置页「检查更新」→ GET gitea API latest release → tag 比对 →
// 有新版下载 afd-client.exe 资产到 下载根/.afd-update/ → 提示用户重启
// 后由启动器替换? 简化: 下载到 exe 同目录 afd-client.exe.new, 用户手动
// 关闭客户端后把 .new 改名 (设置页提示一行命令)。

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// UpdateInfo: 最新版本信息。
type UpdateInfo struct {
	Latest    string `json:"latest"`    // 最新 tag (如 v0.24.1)
	Current   string `json:"current"`   // 当前版本
	AssetURL  string `json:"asset_url"` // exe 资产下载地址
	Size      int64  `json:"size"`
	HasUpdate bool   `json:"has_update"`
	Notes     string `json:"notes,omitempty"`
}

const giteaAPI = "https://git.ll264a.cn/api/v1/repos/ll264/afd-client/releases/latest"

// CheckUpdate: 查询最新 release 并比对当前版本。
func CheckUpdate() (*UpdateInfo, error) {
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(giteaAPI)
	if err != nil {
		return nil, fmt.Errorf("访问 gitea: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gitea 返回 %d", resp.StatusCode)
	}
	var rel struct {
		TagName string `json:"tag_name"`
		Body    string `json:"body"`
		Assets  []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
			Size int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, fmt.Errorf("解析 release: %w", err)
	}
	info := &UpdateInfo{
		Latest:  rel.TagName,
		Current: CurrentVersion(),
		Notes:   rel.Body,
	}
	want := "afd-client-" + runtime.GOOS + ".exe"
	for _, a := range rel.Assets {
		if strings.EqualFold(a.Name, want) || strings.EqualFold(a.Name, "afd-client.exe") {
			info.AssetURL = a.URL
			info.Size = a.Size
			break
		}
	}
	info.HasUpdate = rel.TagName != "" && rel.TagName != CurrentVersion() && info.AssetURL != ""
	return info, nil
}

// DownloadUpdate: 下载新版 exe 到程序目录 (afd-client.exe.new)。
// 返回 .new 文件路径 —— 用户关闭客户端后手动改名替换 (提示里带命令)。
func DownloadUpdate(assetURL string) (string, error) {
	if assetURL == "" {
		return "", fmt.Errorf("release 里没有可用的 Windows 资产")
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	dst := filepath.Join(filepath.Dir(exe), "afd-client.exe.new")
	client := &http.Client{Timeout: 30 * time.Minute}
	resp, err := client.Get(assetURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载返回 %d", resp.StatusCode)
	}
	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, resp.Body)
	cerr := f.Close()
	if err != nil {
		os.Remove(tmp)
		return "", err
	}
	if cerr != nil {
		os.Remove(tmp)
		return "", cerr
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return dst, nil
}

// CurrentVersion: 版本号 (main 包注入, 避免 engine 反向依赖)。
var CurrentVersion = func() string { return "dev" }
