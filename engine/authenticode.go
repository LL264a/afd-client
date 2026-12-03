package engine

// authenticode.go — Authenticode (Windows 数字签名) 校验, 纯标准库实现。
//
// 为什么自己实现: 自更新会把下载到的 exe 放到用户机器上替换正在运行的程序,
// 这是最典型的"远程代码执行"入口。release 资产被换掉、或下载被篡改时,
// 客户端必须拒绝自我替换。Windows 自己的 Get-AuthenticodeSignature 只有
// PowerShell/COM 才有; 走 WinVerifyTrust 又要手写 wintrust.h 的二进制布局
// (union 尺寸算错就 ACCESS_VIOLATION)。这里纯 Go 解析 PE + PKCS#7, 校验三件事:
//
//  1) 文件哈希 = 签名里声明的映像摘要 (内容没被改过)
//  2) 签名覆盖的 messageDigest = 被签名内容的哈希 (签名与内容确实绑在一起)
//  3) 用签名者证书的公钥验证签名本身 (确实是这张证书签的, 不是伪造的 blob)
//
// 三条都过, 才认这个 exe 是发行者签出来的原件。

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"crypto/x509"
	"encoding/asn1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"math/big"
	"os"
	"strings"
)

// AuthenticodeError: 验签失败的原因 (供上层展示给用户)。
type AuthenticodeError struct {
	Reason string
}

func (e *AuthenticodeError) Error() string { return e.Reason }

func authErr(format string, a ...any) error {
	return &AuthenticodeError{Reason: fmt.Sprintf(format, a...)}
}

// --- DER 解析 (最小实现, 只为读 PKCS#7) ---

type derElem struct {
	class    int
	tag      int
	compound bool
	content  []byte
	full     []byte
}

const (
	derClassUniversal = 0
	derClassContext   = 2
	derTagInteger     = 2
	derTagOID         = 6
	derTagOctetString = 4
	derTagSequence    = 16
	derTagSet         = 17
)

// derRead: 读一个 DER 元素, 返回元素与剩余字节。
func derRead(b []byte) (derElem, []byte, error) {
	if len(b) < 2 {
		return derElem{}, nil, fmt.Errorf("DER 长度不足")
	}
	id := b[0]
	elem := derElem{class: int(id >> 6), compound: id&0x20 != 0, tag: int(id & 0x1f)}
	p := 1
	if elem.tag == 0x1f { // 高 tag 号形式
		elem.tag = 0
		for {
			if p >= len(b) {
				return derElem{}, nil, fmt.Errorf("DER tag 截断")
			}
			elem.tag = elem.tag<<7 | int(b[p]&0x7f)
			more := b[p]&0x80 != 0
			p++
			if !more {
				break
			}
		}
	}
	if p >= len(b) {
		return derElem{}, nil, fmt.Errorf("DER 长度截断")
	}
	l := int(b[p])
	p++
	if l&0x80 != 0 {
		n := l & 0x7f
		if n == 0 || n > 4 || p+n > len(b) {
			return derElem{}, nil, fmt.Errorf("DER 长度格式异常")
		}
		l = 0
		for i := 0; i < n; i++ {
			l = l<<8 | int(b[p+i])
		}
		p += n
	}
	if l < 0 || p+l > len(b) {
		return derElem{}, nil, fmt.Errorf("DER 内容越界")
	}
	elem.content = b[p : p+l]
	elem.full = b[:p+l]
	return elem, b[p+l:], nil
}

// derChildren: 拆复合元素的内容为子元素列表。
func derChildren(content []byte) ([]derElem, error) {
	var out []derElem
	rest := content
	for len(rest) > 0 {
		e, r, err := derRead(rest)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
		rest = r
	}
	return out, nil
}

// derOID: 把 OID 元素解成点分字符串 ("1.2.840.113549.1.7.2")。
func derOID(e derElem) (string, error) {
	if e.class != derClassUniversal || e.tag != derTagOID {
		return "", fmt.Errorf("不是 OID 元素")
	}
	b := e.content
	if len(b) == 0 {
		return "", fmt.Errorf("空 OID")
	}
	first := int64(b[0] / 40)
	second := int64(b[0] % 40)
	if first > 2 {
		first, second = 2, int64(b[0])-80
	}
	parts := []string{fmt.Sprintf("%d.%d", first, second)}
	var val uint64
	for i := 1; i < len(b); i++ {
		val = val<<7 | uint64(b[i]&0x7f)
		if b[i]&0x80 == 0 {
			parts = append(parts, fmt.Sprintf("%d", val))
			val = 0
		}
	}
	return strings.Join(parts, "."), nil
}

// derOctetString: 取 OCTET STRING 的内容。
func derOctetString(e derElem) ([]byte, error) {
	if e.class != derClassUniversal || e.tag != derTagOctetString {
		return nil, fmt.Errorf("不是 OCTET STRING")
	}
	return e.content, nil
}

// derAlgorithmOID: AlgorithmIdentifier ::= SEQUENCE { algorithm OID, parameters ANY }
// 取里面的算法 OID。
func derAlgorithmOID(e derElem) (string, error) {
	if e.class != derClassUniversal || e.tag != derTagSequence {
		return "", fmt.Errorf("AlgorithmIdentifier 不是 SEQUENCE")
	}
	kids, err := derChildren(e.content)
	if err != nil || len(kids) == 0 {
		return "", fmt.Errorf("AlgorithmIdentifier 结构不完整")
	}
	return derOID(kids[0])
}

// --- PE 解析 ---

// peLayout: Authenticode 算哈希要用到的 PE 布局信息。
type peLayout struct {
	checksumOff     int // Optional Header 里的 Checksum 字段偏移
	certDirEntryOff int // 数据目录里 Certificate Table 那项的偏移
	certTableOff    int // 证书表在文件里的偏移
	certTableSize   int // 证书表长度
}

// peParse: 解析 PE 头, 取出算 Authenticode 哈希所需的位置。
func peParse(data []byte) (*peLayout, error) {
	if len(data) < 0x40 {
		return nil, authErr("文件太小, 不是 PE")
	}
	if binary.LittleEndian.Uint16(data[0:2]) != 0x5A4D { // 'MZ'
		return nil, authErr("缺少 MZ 头")
	}
	peOff := int(binary.LittleEndian.Uint32(data[0x3c:]))
	if peOff <= 0 || peOff+24 > len(data) {
		return nil, authErr("PE 头偏移越界")
	}
	if string(data[peOff:peOff+4]) != "PE\x00\x00" {
		return nil, authErr("缺少 PE 签名")
	}
	optOff := peOff + 24
	magic := binary.LittleEndian.Uint16(data[optOff:])
	var ddOff int
	switch magic {
	case 0x10b: // PE32
		ddOff = optOff + 96
	case 0x20b: // PE32+
		ddOff = optOff + 112
	default:
		return nil, authErr("未知的 PE 类型 0x%X", magic)
	}
	certDirEntryOff := ddOff + 4*8 // 数据目录第 4 项 = Certificate Table
	if certDirEntryOff+8 > len(data) {
		return nil, authErr("证书表目录越界")
	}
	off := int(binary.LittleEndian.Uint32(data[certDirEntryOff:]))
	size := int(binary.LittleEndian.Uint32(data[certDirEntryOff+4:]))
	if off <= 0 || size <= 0 || off+size > len(data) {
		return nil, authErr("文件没有数字签名")
	}
	return &peLayout{
		checksumOff:     optOff + 64,
		certDirEntryOff: certDirEntryOff,
		certTableOff:    off,
		certTableSize:   size,
	}, nil
}

// authenticodeHash: Authenticode 的 PE 映像哈希。
//
// 按规范跳过三处: Optional Header 的 4 字节 Checksum、数据目录里的 8 字节
// Certificate Table 项、以及文件末尾的属性证书表本身; 其余按顺序哈希。
func authenticodeHash(data []byte, lay *peLayout, h hash.Hash) []byte {
	h.Write(data[:lay.checksumOff])                         // 文件头 → Checksum 前
	h.Write(data[lay.checksumOff+4 : lay.certDirEntryOff])  // 跳过 Checksum
	h.Write(data[lay.certDirEntryOff+8 : lay.certTableOff]) // 跳过证书表目录项
	end := lay.certTableOff + lay.certTableSize             // 跳过证书表本身
	if end < len(data) {
		h.Write(data[end:]) // 其后若有数据则继续哈希
	}
	return h.Sum(nil)
}

// hashByOID: 按摘要算法 OID 取 hash 实现。
func hashByOID(oid string) (func() hash.Hash, error) {
	switch oid {
	case "2.16.840.1.101.3.4.2.1": // SHA-256
		return sha256.New, nil
	case "2.16.840.1.101.3.4.2.2": // SHA-384
		return sha512.New384, nil
	case "2.16.840.1.101.3.4.2.3": // SHA-512
		return sha512.New, nil
	case "1.3.14.3.2.26": // SHA-1 (老签名)
		return sha1.New, nil
	default:
		return nil, authErr("不支持的摘要算法 %s", oid)
	}
}

// cryptoHashForOID: crypto.Hash 版 (给 x509 验签用)。
func cryptoHashForOID(oid string) (crypto.Hash, error) {
	switch oid {
	case "2.16.840.1.101.3.4.2.1":
		return crypto.SHA256, nil
	case "2.16.840.1.101.3.4.2.2":
		return crypto.SHA384, nil
	case "2.16.840.1.101.3.4.2.3":
		return crypto.SHA512, nil
	case "1.3.14.3.2.26":
		return crypto.SHA1, nil
	default:
		return 0, authErr("不支持的摘要算法 %s", oid)
	}
}

// --- PKCS#7 / SignedData ---

const (
	oidSignedData        = "1.2.840.113549.1.7.2"
	oidAttrMessageDigest = "1.2.840.113549.1.9.4"
)

// pkcs7Info: 从签名块里挖出来的关键信息。
type pkcs7Info struct {
	signerCert    *x509.Certificate
	contentDER    []byte // SpcIndirectDataContent (Authenticode 的"被签名内容")
	imageAlgOID   string // 映像摘要算法 (DigestInfo 里那个)
	imageDigest   []byte // 映像摘要 (应等于本地算出的 PE 哈希)
	signedAttrs   []byte // authenticatedAttributes 原始 TLV (验签要用)
	msgDigestAttr []byte // signedAttrs 里的 messageDigest 属性
	sigAlgOID     string // 签名者签名用的摘要算法
	signature     []byte // 签名值
}

// parsePKCS7: 解析 Authenticode 的 PKCS#7 SignedData。
func parsePKCS7(blob []byte) (*pkcs7Info, error) {
	top, _, err := derRead(blob)
	if err != nil {
		return nil, authErr("签名块解析失败: %v", err)
	}
	if top.class != derClassUniversal || top.tag != derTagSequence {
		return nil, authErr("签名块顶层不是 SEQUENCE")
	}
	topKids, err := derChildren(top.content)
	if err != nil {
		return nil, authErr("签名块结构解析失败: %v", err)
	}
	if len(topKids) < 2 {
		return nil, authErr("签名块结构不完整")
	}
	oid, err := derOID(topKids[0])
	if err != nil || oid != oidSignedData {
		return nil, authErr("签名块类型不是 signedData")
	}
	// content [0] EXPLICIT SignedData
	sdHolder := topKids[1]
	if sdHolder.class != derClassContext || sdHolder.tag != 0 {
		return nil, authErr("签名块缺少 signedData 内容")
	}
	sd, _, err := derRead(sdHolder.content)
	if err != nil {
		return nil, authErr("SignedData 解析失败: %v", err)
	}
	sdKids, err := derChildren(sd.content)
	if err != nil {
		return nil, authErr("SignedData 结构解析失败: %v", err)
	}
	var contentInfo, certsElem, signerInfos *derElem
	for i := range sdKids {
		k := &sdKids[i]
		switch {
		case k.class == derClassUniversal && k.tag == derTagSequence && contentInfo == nil:
			contentInfo = k
		case k.class == derClassContext && k.tag == 0:
			certsElem = k
		case k.class == derClassUniversal && k.tag == derTagSet && certsElem != nil && signerInfos == nil:
			signerInfos = k
		}
	}
	if contentInfo == nil || certsElem == nil || signerInfos == nil {
		return nil, authErr("SignedData 缺少内容/证书/签名者")
	}

	// contentInfo ::= SEQUENCE { contentType OID, content [0] EXPLICIT SpcIndirectDataContent }
	ciKids, err := derChildren(contentInfo.content)
	if err != nil || len(ciKids) < 2 {
		return nil, authErr("contentInfo 结构不完整")
	}
	spcHolder := ciKids[1]
	if spcHolder.class != derClassContext || spcHolder.tag != 0 {
		return nil, authErr("缺少 SpcIndirectDataContent")
	}
	spc, _, err := derRead(spcHolder.content)
	if err != nil {
		return nil, authErr("SpcIndirectDataContent 解析失败: %v", err)
	}
	// SpcIndirectDataContent ::= SEQUENCE { data, messageDigest DigestInfo }
	spcKids, err := derChildren(spc.content)
	if err != nil || len(spcKids) < 2 {
		return nil, authErr("SpcIndirectDataContent 结构不完整")
	}
	// DigestInfo ::= SEQUENCE { digestAlgorithm AlgorithmIdentifier, digest OCTET STRING }
	digestInfo, err := derChildren(spcKids[1].content)
	if err != nil || len(digestInfo) < 2 {
		return nil, authErr("DigestInfo 结构不完整")
	}
	imgAlgOID, err := derAlgorithmOID(digestInfo[0])
	if err != nil {
		return nil, authErr("映像摘要算法解析失败: %v", err)
	}
	imgHash, err := derOctetString(digestInfo[1])
	if err != nil {
		return nil, authErr("映像摘要解析失败: %v", err)
	}

	// 签名者
	siElems, err := derChildren(signerInfos.content)
	if err != nil || len(siElems) == 0 {
		return nil, authErr("签名者信息为空")
	}
	si, _, err := derRead(siElems[0].full)
	if err != nil {
		return nil, authErr("SignerInfo 解析失败: %v", err)
	}
	siKids, err := derChildren(si.content)
	if err != nil || len(siKids) < 4 {
		return nil, authErr("SignerInfo 结构不完整")
	}
	// issuerAndSerialNumber
	ias, _, err := derRead(siKids[1].full)
	if err != nil {
		return nil, authErr("IssuerAndSerialNumber 解析失败: %v", err)
	}
	iasKids, err := derChildren(ias.content)
	if err != nil || len(iasKids) < 2 {
		return nil, authErr("IssuerAndSerialNumber 结构不完整")
	}
	issuerRaw := iasKids[0].full
	var serial *big.Int
	if _, err := asn1.Unmarshal(iasKids[1].full, &serial); err != nil {
		return nil, authErr("序列号解析失败: %v", err)
	}
	// 签名用的摘要算法
	sigAlgOID, err := derAlgorithmOID(siKids[2])
	if err != nil {
		return nil, authErr("签名摘要算法解析失败: %v", err)
	}
	// authenticatedAttributes [0] IMPLICIT / encryptedDigest OCTET STRING
	var attrsElem *derElem
	var signature []byte
	for i := 3; i < len(siKids); i++ {
		k := &siKids[i]
		switch {
		case k.class == derClassContext && k.tag == 0 && attrsElem == nil:
			attrsElem = k
		case k.class == derClassUniversal && k.tag == derTagOctetString && signature == nil:
			signature, _ = derOctetString(*k)
		}
	}
	if attrsElem == nil {
		return nil, authErr("缺少 authenticatedAttributes")
	}
	if signature == nil {
		return nil, authErr("缺少签名值")
	}
	// 里面的 messageDigest 属性
	var msgDigest []byte
	attrElems, err := derChildren(attrsElem.content)
	if err != nil {
		return nil, authErr("签名属性解析失败: %v", err)
	}
	for _, a := range attrElems {
		attrKids, err := derChildren(a.content)
		if err != nil || len(attrKids) < 2 {
			continue
		}
		attrOID, err := derOID(attrKids[0])
		if err != nil || attrOID != oidAttrMessageDigest {
			continue
		}
		valSet, err := derChildren(attrKids[1].content)
		if err != nil || len(valSet) == 0 {
			continue
		}
		if v, err := derOctetString(valSet[0]); err == nil {
			msgDigest = v
		}
	}
	if msgDigest == nil {
		return nil, authErr("签名属性里没有 messageDigest")
	}

	// 证书: 按 issuer+serial 找签名者
	certElems, err := derChildren(certsElem.content)
	if err != nil {
		return nil, authErr("证书列表解析失败: %v", err)
	}
	var signer *x509.Certificate
	for _, ce := range certElems {
		cert, err := x509.ParseCertificate(ce.full)
		if err != nil {
			continue
		}
		if !strings.EqualFold(string(cert.RawIssuer), string(issuerRaw)) {
			continue
		}
		if cert.SerialNumber.Cmp(serial) != 0 {
			continue
		}
		signer = cert
		break
	}
	if signer == nil {
		return nil, authErr("找不到签名者证书")
	}

	return &pkcs7Info{
		signerCert:    signer,
		contentDER:    spc.content, // SpcIndirectDataContent 的 SEQUENCE 内容 (messageDigest 的输入)
		imageAlgOID:   imgAlgOID,
		imageDigest:   imgHash,
		signedAttrs:   attrsElem.full,
		msgDigestAttr: msgDigest,
		sigAlgOID:     sigAlgOID,
		signature:     signature,
	}, nil
}

// --- 对外 API ---

// AuthenticodeVerify: 校验文件的 Authenticode 签名。
// 通过时返回签名者证书的 SHA-1 指纹 (Windows 属性里显示的那个"指纹")。
func AuthenticodeVerify(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	lay, err := peParse(data)
	if err != nil {
		return "", err
	}
	// 证书表 → WIN_CERTIFICATE → PKCS#7
	table := data[lay.certTableOff : lay.certTableOff+lay.certTableSize]
	if len(table) < 8 {
		return "", authErr("签名块长度异常")
	}
	certLen := int(binary.LittleEndian.Uint32(table[0:]))
	certType := binary.LittleEndian.Uint16(table[6:])
	if certType != 2 { // WIN_CERT_TYPE_PKCS_SIGNED_DATA
		return "", authErr("签名块类型不是 PKCS#7 (%d)", certType)
	}
	if certLen < 8 || certLen > len(table) {
		return "", authErr("签名块长度越界")
	}
	p7, err := parsePKCS7(table[8:certLen])
	if err != nil {
		return "", err
	}

	// 1) 本地算出的 PE 映像哈希 == 签名里声明的映像摘要
	hashNew, err := hashByOID(p7.imageAlgOID)
	if err != nil {
		return "", err
	}
	local := authenticodeHash(data, lay, hashNew())
	if subtle.ConstantTimeCompare(local, p7.imageDigest) != 1 {
		return "", authErr("文件内容与签名不匹配 (映像摘要不符: 文件被改过)")
	}

	// 2) 签名覆盖的 messageDigest == 被签名内容的哈希
	//    注意: Authenticode 的 messageDigest 算的是 SpcIndirectDataContent 的
	//    SEQUENCE *内容* (不含 tag/length), 不是整个 TLV —— 实测确认。
	sigHashNew, err := hashByOID(p7.sigAlgOID)
	if err != nil {
		return "", err
	}
	contentHash := sigHashNew()
	contentHash.Write(p7.contentDER)
	if subtle.ConstantTimeCompare(contentHash.Sum(nil), p7.msgDigestAttr) != 1 {
		return "", authErr("签名与内容未绑定 (messageDigest 不符)")
	}

	// 3) 用签名者证书的公钥验证签名本身
	//    CMS 规则: 签名覆盖的是 authenticatedAttributes 以 SET (0x31) 重新编码的 DER,
	//    而文件里存的是 [0] IMPLICIT (0xA0) —— 换掉首字节 tag 即可。
	if len(p7.signedAttrs) < 2 {
		return "", authErr("签名属性为空")
	}
	toVerify := make([]byte, len(p7.signedAttrs))
	copy(toVerify, p7.signedAttrs)
	toVerify[0] = 0x31 // universal SET
	cryptoHash, err := cryptoHashForOID(p7.sigAlgOID)
	if err != nil {
		return "", err
	}
	h := sigHashNew()
	h.Write(toVerify)
	digest := h.Sum(nil)
	switch pub := p7.signerCert.PublicKey.(type) {
	case *rsa.PublicKey:
		if err := rsa.VerifyPKCS1v15(pub, cryptoHash, digest, p7.signature); err != nil {
			return "", authErr("签名验证未通过 (公钥不匹配或签名被伪造)")
		}
	case *ecdsa.PublicKey:
		if !ecdsa.VerifyASN1(pub, digest, p7.signature) {
			return "", authErr("签名验证未通过 (公钥不匹配或签名被伪造)")
		}
	default:
		return "", authErr("不支持的签名公钥类型")
	}

	return certThumbprint(p7.signerCert), nil
}

// AuthenticodeSignerThumbprint: 文件签名者的证书指纹 (没有签名则报错)。
func AuthenticodeSignerThumbprint(path string) (string, error) {
	return AuthenticodeVerify(path)
}

// certThumbprint: 证书的 SHA-1 指纹 (大写十六进制)。
func certThumbprint(cert *x509.Certificate) string {
	sum := sha1.Sum(cert.Raw)
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

// AuthenticodeChainTrusted: 签名者证书的链能否被本机信任。
//
// 两种情况算可信:
//   - 公共 CA 签发的证书 (链能一路验证到系统根)
//   - 自签证书但已导入本机「受信任的根证书颁发机构」(安装器的可选任务会做这件事)
//
// 没导入信任库的自签证书 → 不可信, 此时靠"指纹与当前客户端一致"来认发行者。
func AuthenticodeChainTrusted(cert *x509.Certificate) bool {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		return false
	}
	_, err = cert.Verify(x509.VerifyOptions{
		Roots:     pool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
	})
	return err == nil
}

// updateSignatureDecision: 自更新替换的放行策略 (抽出来便于单测)。
//
//   - 签名者与当前运行的客户端同一张证书 → 放行 (自签场景: 这就是"同一个发行者")
//   - 签名者的证书链本机可信 (公共 CA, 或已导入信任库的自签证书) → 放行
//     (将来换正式证书时不该因为"和旧版不是同一张证书"而误杀合法更新)
//
// 其余情况 (无签名 / 摘要不符 / 别人自签的证书) 一律拒绝替换。
func updateSignatureDecision(got, expected string, chainTrusted bool) error {
	if expected != "" && strings.EqualFold(got, expected) {
		return nil
	}
	if chainTrusted {
		return nil
	}
	if expected == "" {
		return fmt.Errorf("新版程序的签名者 (%s) 既不是当前客户端的发行者, 证书链也不受本机信任, 拒绝替换", got)
	}
	return fmt.Errorf("新版程序的签名者 (%s) 与当前客户端 (%s) 不一致, 且证书链不受本机信任, 拒绝替换", got, expected)
}

// verifyUpdateSignature: 下载完成、落地之前的签名把关。
func verifyUpdateSignature(path string) error {
	got, err := AuthenticodeVerify(path)
	if err != nil {
		return fmt.Errorf("新版程序签名校验未通过: %w", err)
	}
	expected := ""
	if self, err := os.Executable(); err == nil {
		if t, err := AuthenticodeVerify(self); err == nil {
			expected = t
		}
	}
	trusted := false
	if cert, err := AuthenticodeSignerCert(path); err == nil {
		trusted = AuthenticodeChainTrusted(cert)
	}
	return updateSignatureDecision(got, expected, trusted)
}

// AuthenticodeSignerCert: 取文件签名者证书 (用于链可信判断)。
func AuthenticodeSignerCert(path string) (*x509.Certificate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lay, err := peParse(data)
	if err != nil {
		return nil, err
	}
	table := data[lay.certTableOff : lay.certTableOff+lay.certTableSize]
	if len(table) < 8 {
		return nil, authErr("签名块长度异常")
	}
	certLen := int(binary.LittleEndian.Uint32(table[0:]))
	if certLen < 8 || certLen > len(table) {
		return nil, authErr("签名块长度越界")
	}
	p7, err := parsePKCS7(table[8:certLen])
	if err != nil {
		return nil, err
	}
	return p7.signerCert, nil
}
