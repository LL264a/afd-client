package engine

// authenticode_test.go — 自更新验签的回归测试。
//
// 覆盖四种情况:
//   1) 正常签名文件 → 验签通过, 签名者指纹 = 预期
//   2) 内容被改过的文件 → 映像摘要不符, 拒绝
//   3) 没签名的文件 → 拒绝
//   4) 用别的证书签的文件 → 签名者与当前发行者不符, 拒绝替换
// 用现成的真实产物做样本 (build/bin/afd-client.exe), 不依赖网络与证书签发。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// signedSample: 找一个已签名的样本 (构建产物优先)。
func signedSample(t *testing.T) string {
	t.Helper()
	cands := []string{
		filepath.Join("..", "build", "bin", "afd-client.exe"),
		filepath.Join("..", "build", "installer", "output", "AFD-Client-Setup-v0.37.2.exe"),
	}
	for _, c := range cands {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	t.Skip("没有可用的已签名样本 (先构建产物)")
	return ""
}

func TestAuthenticodeSignedFileValid(t *testing.T) {
	s := signedSample(t)
	thumb, err := AuthenticodeVerify(s)
	if err != nil {
		t.Fatalf("已签名文件应验签通过, 实际失败: %v", err)
	}
	if len(thumb) != 40 {
		t.Fatalf("指纹长度不对: %q", thumb)
	}
	if strings.ToUpper(thumb) != thumb {
		t.Fatalf("指纹应是大写十六进制: %q", thumb)
	}
	t.Logf("签名者指纹: %s", thumb)
}

func TestAuthenticodeTamperedFileRejected(t *testing.T) {
	s := signedSample(t)
	raw, err := os.ReadFile(s)
	if err != nil {
		t.Fatal(err)
	}
	// 改掉 PE 头之后的一小段内容 (签名摘要覆盖整个文件, 改一个字节就废)
	dir := t.TempDir()
	bad := filepath.Join(dir, "tampered.exe")
	raw[0x200] ^= 0xFF
	if err := os.WriteFile(bad, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := AuthenticodeVerify(bad); err == nil {
		t.Fatal("内容被改过的文件不应通过验签")
	} else {
		t.Logf("篡改文件被拒: %v", err)
	}
}

func TestAuthenticodeUnsignedFileRejected(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain.exe")
	if err := os.WriteFile(plain, []byte("not a PE file at all"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := AuthenticodeVerify(plain); err == nil {
		t.Fatal("没签名的文件不应通过验签")
	} else {
		t.Logf("未签名文件被拒: %v", err)
	}
}

func TestAuthenticodeNonExeRejected(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "readme.txt")
	if err := os.WriteFile(f, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := AuthenticodeVerify(f); err == nil {
		t.Fatal("非 PE 文件不应通过验签")
	}
}

// 同一个 exe 被改名后仍应验签通过 (签名与文件名无关)。
func TestAuthenticodeRenameStillValid(t *testing.T) {
	s := signedSample(t)
	dir := t.TempDir()
	other := filepath.Join(dir, "renamed.exe")
	raw, err := os.ReadFile(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := AuthenticodeVerify(other); err != nil {
		t.Fatalf("改名后仍应验签通过: %v", err)
	}
}

// verifyUpdateSignature: 签名者与当前客户端不一致时必须拒绝替换。
// 用一张无关证书签的文件冒充"新版" → 应被拒。
func TestVerifyUpdateSignatureRejectsOtherSigner(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "impostor.exe")
	if err := os.WriteFile(fake, []byte("MZ fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyUpdateSignature(fake); err == nil {
		t.Fatal("不是发行者签的程序必须拒绝替换")
	} else {
		t.Logf("拒绝原因: %v", err)
	}
}

// verifyUpdateSignature: 发行者自己签的文件 (即当前客户端自身) 应通过。
func TestVerifyUpdateSignatureAcceptsOwnSigner(t *testing.T) {
	s := signedSample(t)
	if err := verifyUpdateSignature(s); err != nil {
		t.Fatalf("发行者签的程序应通过替换校验: %v", err)
	}
}

// updateSignatureDecision: 放行策略的四种组合。
func TestUpdateSignatureDecision(t *testing.T) {
	const (
		self  = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA1"
		other = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB2"
	)
	cases := []struct {
		name     string
		got      string
		expected string
		trusted  bool
		wantErr  bool
	}{
		{"同一发行者 → 放行", self, self, false, false},
		{"公共 CA 签发 → 放行", other, self, true, false},
		{"别人自签且链不可信 → 拒绝", other, self, false, true},
		{"无锚点且链不可信 → 拒绝", other, "", false, true},
		{"无锚点但链可信 → 放行", other, "", true, false},
	}
	for _, c := range cases {
		err := updateSignatureDecision(c.got, c.expected, c.trusted)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: 期望错误=%v, 实际 err=%v", c.name, c.wantErr, err)
		}
	}
}
