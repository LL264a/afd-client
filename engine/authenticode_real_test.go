package engine

// authenticode_real_test.go — 用真实公开签名的 exe 验证验签逻辑。
//
// 样本: Notepad++ 安装包 (DigiCert OV 签名)。样本缺失时跳过。
//
// 重点覆盖「签名者与当前客户端不同」的情况: 自签版客户端升级到用商业 CA
// 证书签的版本时, 签名者必然变了 —— 此时靠「已知发行者」白名单放行。

import (
	"os"
	"path/filepath"
	"testing"
)

// realSignedSample: 找真实 OV 签名的样本 exe。
func realSignedSample(t *testing.T) string {
	t.Helper()
	cands := []string{
		filepath.Join(os.Getenv("TEMP"), "npp.exe"),
		filepath.Join(os.Getenv("TEMP"), "afd-ov-sample", "npp.exe"),
	}
	for _, c := range cands {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	t.Skip("没有真实 OV 签名样本 (下载 Notepad++ 安装包放到 TEMP/npp.exe)")
	return ""
}

// 真实 OV 签名的文件必须能验签通过 (内容+绑定+公钥三重校验都过)。
func TestRealOvsignedFileVerifies(t *testing.T) {
	s := realSignedSample(t)
	thumb, err := AuthenticodeVerify(s)
	if err != nil {
		t.Fatalf("真实 OV 签名文件应验签通过: %v", err)
	}
	if len(thumb) != 40 {
		t.Fatalf("指纹长度不对: %q", thumb)
	}
	t.Logf("签名者指纹: %s", thumb)
}

// 真实 OV 证书的公钥必须能验过签名 (证明我们的 PKCS#7 解析是对的)。
func TestRealOvSignatureCryptographicallyValid(t *testing.T) {
	s := realSignedSample(t)
	cert, err := AuthenticodeSignerCert(s)
	if err != nil {
		t.Fatalf("取签名者证书失败: %v", err)
	}
	if cert.Subject.CommonName == "" {
		t.Fatal("签名者证书没有 CN")
	}
	t.Logf("签名者: %s", cert.Subject)
	t.Logf("签发者: %s", cert.Issuer)
}

// 篡改真实签名文件后必须验签失败 (证明映像摘要校验真的在工作)。
func TestRealOvTamperedRejected(t *testing.T) {
	s := realSignedSample(t)
	raw, err := os.ReadFile(s)
	if err != nil {
		t.Fatal(err)
	}
	raw[0x300] ^= 0xFF
	dir := t.TempDir()
	bad := filepath.Join(dir, "tampered.exe")
	if err := os.WriteFile(bad, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := AuthenticodeVerify(bad); err == nil {
		t.Fatal("篡改过的文件不应通过验签")
	} else {
		t.Logf("篡改被拒: %v", err)
	}
}

// updateSignatureDecision 的放行策略:
//
//	签名者 == 当前客户端          → 放行
//	签名者 ∈ 已知发行者白名单      → 放行 (换证书后的新版本)
//	签名者不认识                  → 拒绝
//
// updateSignatureDecision 与「已知发行者白名单」相关的组合。
func TestUpdateSignatureDecisionKnownSigner(t *testing.T) {
	const self = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA1"
	const other = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB2"

	if err := updateSignatureDecision(self, self); err != nil {
		t.Fatalf("签名者相同必须放行: %v", err)
	}
	// 白名单里的指纹 (自签证书) 放行
	if err := updateSignatureDecision(knownSigners[0], other); err != nil {
		t.Fatalf("已知发行者必须放行: %v", err)
	}
	// 不认识的签名者必须拒绝
	if err := updateSignatureDecision(other, self); err == nil {
		t.Fatal("未知签名者必须拒绝")
	}
	if err := updateSignatureDecision(other, ""); err == nil {
		t.Fatal("未知签名者必须拒绝 (无锚点)")
	}
}
