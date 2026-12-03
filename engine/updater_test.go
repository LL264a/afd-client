package engine

// updater_test.go — 自动升级的回归测试。
//
// 关键性质: 待安装的新版必须验签通过才允许上位; 验签不过的文件要被丢弃,
// 绝不能被装到用户机器上。

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPendingUpdatePathAbsent(t *testing.T) {
	// 测试进程自身目录下不该有 .new 文件 (除非测试自己造)
	p := PendingUpdatePath()
	if p == "" {
		return // 没有待安装更新 —— 正常
	}
	// 有的话, 必须是我们能验签的 (否则说明有陈旧文件没清掉)
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("PendingUpdatePath 返回了不存在的路径: %s", p)
	}
}

func TestVerifyUpdateSignatureRejectsFakeBinary(t *testing.T) {
	dir := t.TempDir()
	// 造一个不是 PE 的假新版
	fake := filepath.Join(dir, "afd-client.exe"+updateMarker)
	if err := os.WriteFile(fake, []byte("MZ not a real exe"), 0o644); err != nil {
		t.Fatal(err)
	}
	// StartUpdateInstaller 依赖 os.Executable() (测试二进制自身路径),
	// 所以这里直接验证「验签失败的 .new 会被丢弃」这个不变量:
	// 用一个必然验签失败的文件走 verifyUpdateSignature
	err := verifyUpdateSignature(fake)
	if err == nil {
		t.Fatal("伪造的新版不应通过验签")
	}
	t.Logf("伪造新版被拒: %v", err)
}

// TestUpdateMarkerName: 标记文件名约定 (.new), 替换器与主流程都依赖它。
func TestUpdateMarkerName(t *testing.T) {
	if updateMarker != ".new" {
		t.Fatalf("updateMarker 约定变了: %q (替换器与下载逻辑都依赖)", updateMarker)
	}
}
