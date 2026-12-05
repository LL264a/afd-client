package engine

// update_e2e_test.go — 自更新链路的端到端测试 (需要网络)。
//
// 真实走一遍: 查 gitea 最新 release → 下载资产 → 验签 → 落地 .new。
// 默认跳过 (打 -run TestUpdateE2E 或设 AFD_E2E_UPDATE=1 才跑),
// 避免普通 `go test` 因网络问题红。

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUpdateE2EDownloadAndVerify(t *testing.T) {
	if os.Getenv("AFD_E2E_UPDATE") != "1" {
		t.Skip("需要网络与已发布的 release (设 AFD_E2E_UPDATE=1 才跑)")
	}
	old := CurrentVersion
	CurrentVersion = func() string { return "v0.0.0" } // 强制认为有新版
	defer func() { CurrentVersion = old }()

	info, err := CheckUpdate()
	if err != nil {
		t.Fatalf("CheckUpdate 失败: %v", err)
	}
	if !info.HasUpdate || info.AssetURL == "" {
		t.Fatalf("应发现可下载的新版, got hasUpdate=%v url=%q", info.HasUpdate, info.AssetURL)
	}
	t.Logf("发现新版 %s (%.1f MB)", info.Latest, float64(info.Size)/1048576)

	dst := filepath.Join(t.TempDir(), "afd-client.exe.new")
	// 顺带验证进度回调真的被调用
	var gotDownloaded, gotTotal int64
	if err := downloadVerified(info.AssetURL, dst, func(d, tot int64) {
		gotDownloaded, gotTotal = d, tot
	}); err != nil {
		t.Fatalf("下载+验签失败: %v", err)
	}
	defer os.Remove(dst)
	if gotDownloaded <= 0 {
		t.Fatal("进度回调未被调用")
	}
	t.Logf("进度回调: %d/%d 字节", gotDownloaded, gotTotal)

	// 落地的东西必须真的是签名文件
	thumb, err := AuthenticodeVerify(dst)
	if err != nil {
		t.Fatalf("下载的文件未通过验签: %v", err)
	}
	t.Logf("下载并验签通过, 签名者 %s", thumb)

	// 半成品不该残留
	if _, err := os.Stat(dst + ".part"); err == nil {
		t.Fatal("不应留下 .part 半成品")
	}
}
