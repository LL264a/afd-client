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
	// v0.30.3: 数值比较 (v 前缀剥离, 逐段 int) —— 旧版纯字符串不等,
	// release 回滚/任意 tag 都误报"发现新版"
	info.HasUpdate = rel.TagName != "" && info.AssetURL != "" && versionLess(CurrentVersion(), rel.TagName)
	return info, nil
}

// versionLess: a < b (语义化逐段比较; v 前缀剥离, 缺段补 0, 非数字段按 0)。
func versionLess(a, b string) bool {
	// v0.35.0: dev/未知版本号一律不比 —— parseVer 遇非数字段得 0,
	// "dev" 解析成 [0,0,0], 任何正式版都比它大 → 开发构建点「检查更新」
	// 永远报"有新版"。
	if !isReleaseVersion(a) || !isReleaseVersion(b) {
		return false
	}
	pa, pb := parseVer(a), parseVer(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] < pb[i]
		}
	}
	return false
}

// isReleaseVersion: 版本号是否形如 v1.2.3 (各段纯数字)。
func isReleaseVersion(v string) bool {
	v = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(v), "v"), "V")
	parts := strings.Split(v, ".")
	if len(parts) < 2 {
		return false
	}
	for _, seg := range parts {
		if seg == "" {
			return false
		}
		for _, r := range seg {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

func parseVer(v string) [3]int {
	v = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(v), "v"), "V")
	var out [3]int
	for i, seg := range strings.SplitN(v, ".", 3) {
		if i >= 3 {
			break
		}
		n := 0
		for _, r := range seg {
			if r < '0' || r > '9' {
				break // 忽略后缀 (-rc1 / beta)
			}
			n = n*10 + int(r-'0')
		}
		out[i] = n
	}
	return out
}

// DownloadUpdate: 下载新版 exe 并安排自动安装。
//
// 流程: 下载 → 验签 → 放在 <exe>.new → 客户端下次退出并重启时自动上位
// (Windows 不允许覆盖正在运行的 exe, 替换由独立替换器进程完成,
// 见 updater_windows.go)。
//
// v0.37.2: 落地前验签 —— 摘要不符 / 不是发行者签的 → 删掉半成品并报错,
// 绝不把没验过的二进制留给用户替换 (release 资产被换掉是最坏情况)。
//
// v0.37.4: 下载进度回调 (onProgress) —— 新版有 25MB+, 不给进度用户只能干等。
func DownloadUpdate(assetURL string, onProgress func(downloaded, total int64)) (string, error) {
	if assetURL == "" {
		return "", fmt.Errorf("release 里没有可用的 Windows 资产")
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	dst := filepath.Join(filepath.Dir(exe), "afd-client.exe"+updateMarker)
	if err := downloadVerified(assetURL, dst, onProgress); err != nil {
		return "", err
	}
	return dst, nil
}

// downloadVerified: 下载到 dst 并验签; 任何一步失败都不留下半成品。
func downloadVerified(assetURL, dst string, onProgress func(downloaded, total int64)) error {
	client := &http.Client{Timeout: 30 * time.Minute}
	resp, err := client.Get(assetURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("下载返回 %d", resp.StatusCode)
	}
	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	// defer 兜底: 各分支自己 Close + Remove, 但中途 panic 时会漏掉文件句柄
	// (Windows 上文件被占着, 下次 os.Create 会失败)
	closed := false
	defer func() {
		if !closed {
			f.Close()
			os.Remove(tmp)
		}
	}()
	// 进度回调: 每 256KB 报一次 (太密会刷爆 IPC 通道)
	var body io.Reader = resp.Body
	var pr *progressReader
	if onProgress != nil {
		pr = &progressReader{r: resp.Body, total: resp.ContentLength, cb: onProgress}
		body = pr
	}
	n, err := io.Copy(f, body)
	// 收尾补报一次最终值 —— 不补的话最后不足 256KB 的尾巴不报, 用户看到的
	// 进度会永远停在 90% 上下然后直接跳到"下载完成"
	if pr != nil && pr.read > 0 && pr.read != pr.reported {
		pr.reported = pr.read
		pr.cb(pr.read, pr.total)
	}
	if resp.ContentLength > 0 && n != resp.ContentLength {
		f.Close()
		closed = true
		os.Remove(tmp)
		return fmt.Errorf("下载不完整: %d/%d 字节 (连接被截断?)", n, resp.ContentLength)
	}
	cerr := f.Close()
	closed = true
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if cerr != nil {
		os.Remove(tmp)
		return cerr
	}
	// 验签: 不通过就删掉, 不留 .new
	if err := verifyUpdateSignature(tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// progressReader: 包住下载流, 每 256KB 报一次进度。
type progressReader struct {
	r        io.Reader
	total    int64
	read     int64
	reported int64 // 已上报到的字节数 (用于收尾补报)
	cb       func(downloaded, total int64)
	since    int64 // 距上次上报的字节数
}

const progressStep = 256 * 1024

func (pr *progressReader) Read(p []byte) (int, error) {
	n, err := pr.r.Read(p)
	if n > 0 {
		pr.read += int64(n)
		pr.since += int64(n)
		if pr.since >= progressStep {
			pr.since = 0
			pr.reported = pr.read
			pr.cb(pr.read, pr.total)
		}
	}
	return n, err
}

// CurrentVersion: 版本号 (main 包注入, 避免 engine 反向依赖)。
var CurrentVersion = func() string { return "dev" }
