package engine

// hls.go — v0.24.0: HLS (m3u8) 下载引擎。纯标准库。
//
// 工作方式: 探测时解析 m3u8 (多码率主列表选最高, 媒体列表展开分段),
// 每个分段当作一个"段"复用 chunks 的 done 记账; 分段**并发下载**但
// **按序写入** (TS 流直接拼接即可播放); #EXT-X-KEY AES-128-CBC 自动
// 解密 (key 按 URI 缓存); 断点续传 = 已写前缀有效, 未写段重下。
// 不支持 live 直播流 (无 #EXT-X-ENDLIST 时报错)。

import (
	"bufio"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// hlsSegment: 一个媒体分段。
type hlsSegment struct {
	URL    string
	KeyURI string // "" = 不加密
	IV     string // hex; "" = 用段序号 (默认 IV 语义)
	Dur    float64
}

// hlsPlaylist: 解析结果 (媒体级播放列表)。
type hlsPlaylist struct {
	Segments []hlsSegment
	Target   float64 // 最大段时长
	MediaSeq int64   // v0.34.0: #EXT-X-MEDIA-SEQUENCE (默认 IV 语义用)
}

var reExtINF = regexp.MustCompile(`#EXTINF:([\d.]+)`)
var reAttrPair = regexp.MustCompile(`([A-Z0-9-]+)=("[^"]*"|[^,]*)`)

// parseHLS: 解析媒体级 m3u8 文本 (base = 相对 URL 解析基准)。
func parseHLS(body string, base string) (*hlsPlaylist, error) {
	if !strings.Contains(body, "#EXTM3U") {
		return nil, errors.New("不是 m3u8 播放列表")
	}
	// v0.30.3: live 直播流检测 (无 #EXT-X-ENDLIST = 播放列表还会增长) ——
	// 旧版静默当 VOD 下载, 用户得到一个只有当前窗口的截断文件还标"已完成"。
	if !strings.Contains(body, "#EXT-X-ENDLIST") && strings.Contains(body, "#EXT-X-TARGETDURATION") {
		return nil, errors.New("直播流 (live) 暂不支持 — 播放列表无 #EXT-X-ENDLIST, 下载只会得到截断片段")
	}
	pl := &hlsPlaylist{}
	var key string
	var iv string
	var dur float64
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "#EXT-X-KEY"):
			attrs := parseHLSAttrs(line)
			m := attrs["METHOD"]
			if m == "NONE" {
				key, iv = "", ""
			} else if m == "AES-128" {
				uri := strings.Trim(attrs["URI"], `"`)
				if uri == "" {
					return nil, errors.New("EXT-X-KEY 缺 URI")
				}
				key = absURL(base, uri)
				iv = strings.Trim(attrs["IV"], `"`)
			} else {
				return nil, fmt.Errorf("不支持的加密方式 %q (仅支持 AES-128)", m)
			}
		case strings.HasPrefix(line, "#EXT-X-STREAM-INF"):
			return nil, errors.New("这是多码率主列表") // 调用方先选流
		case strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"):
			// v0.34.0: RFC 8216 —— 缺 IV 属性时默认 IV = 媒体序列号
			// (MEDIA-SEQUENCE + 段下标), 不是 0-based 下标。非零
			// MEDIA-SEQUENCE 的 AES-128 列表旧版解密出垃圾还标 done。
			if v, perr := strconv.ParseInt(strings.TrimPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"), 10, 64); perr == nil {
				pl.MediaSeq = v
			}
		case strings.HasPrefix(line, "#EXTINF:"):
			if m := reExtINF.FindStringSubmatch(line); m != nil {
				dur, _ = strconv.ParseFloat(m[1], 64)
			}
		case strings.HasPrefix(line, "#"):
			// 其它标签忽略
		default:
			u := absURL(base, line)
			if u == "" {
				continue
			}
			seg := hlsSegment{URL: u, KeyURI: key, IV: iv, Dur: dur}
			if seg.IV == "" && pl.MediaSeq > 0 {
				// 默认 IV 解析期烘焙成显式值 (媒体序列号), 下游
				// defaultIV(0-based idx) 的回退只服务 MediaSeq==0 列表。
				seg.IV = defaultIV(pl.MediaSeq + int64(len(pl.Segments)))
			}
			pl.Segments = append(pl.Segments, seg)
			pl.Target = maxF(pl.Target, dur)
			dur = 0
		}
	}
	if len(pl.Segments) == 0 {
		return nil, errors.New("播放列表没有分段")
	}
	return pl, nil
}

func parseHLSAttrs(line string) map[string]string {
	out := map[string]string{}
	i := strings.Index(line, ":")
	if i < 0 {
		return out
	}
	for _, m := range reAttrPair.FindAllStringSubmatch(line[i+1:], -1) {
		out[m[1]] = m[2]
	}
	return out
}

// absURL: 相对 → 绝对 (base 为播放列表 URL)。
func absURL(base, ref string) string {
	b, err := url.Parse(base)
	if err != nil {
		return ref
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	return b.ResolveReference(r).String()
}

func maxF(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// isHLSURL: URL 看起来是 m3u8 (探测前的快速猜测)。
func isHLSURL(raw string) bool {
	u := strings.ToLower(strings.TrimSpace(raw))
	i := strings.IndexAny(u, "?#")
	if i >= 0 {
		u = u[:i]
	}
	return strings.HasSuffix(u, ".m3u8")
}

// fetchHLSPlaylist: 拉取并解析播放列表 (多码率主列表自动选最高带宽流)。
// 无凭证形态 (剪贴板/直链粘贴入口)。
func (c *Client) fetchHLSPlaylist(rawURL string) (*hlsPlaylist, error) {
	return c.fetchHLSPlaylistSrc(Source{URL: rawURL, Label: sourceHostOf(rawURL), Kind: "url"})
}

// fetchHLSPlaylistSrc: 带 Source 的播放列表拉取 —— Cookie/Bearer/站点认证头
// 一并生效 (v0.36.0: 此前 m3u8 请求裸奔, AFD 私有面板的 m3u8 / 需 Referer
// 的站点走不了 HLS)。
func (c *Client) fetchHLSPlaylistSrc(s Source) (*hlsPlaylist, error) {
	body, _, err := c.fetchTextAuth(s)
	if err != nil {
		return nil, err
	}
	if strings.Contains(body, "#EXT-X-STREAM-INF") {
		// 多码率主列表: 每个 STREAM-INF 的下一行 = 流 URI, 选 BANDWIDTH 最高者
		ls := strings.Split(body, "\n")
		bestURI, bestBW := "", -1
		for i, line := range ls {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "#EXT-X-STREAM-INF") {
				continue
			}
			attrs := parseHLSAttrs(line)
			bw, _ := strconv.Atoi(strings.Trim(attrs["BANDWIDTH"], "\""))
			for j := i + 1; j < len(ls); j++ {
				nl := strings.TrimSpace(ls[j])
				if nl == "" || strings.HasPrefix(nl, "#") {
					continue
				}
				if bw > bestBW {
					bestBW = bw
					bestURI = absURL(s.URL, nl)
				}
				break
			}
		}
		if bestURI == "" {
			return nil, errors.New("主列表里没有可用的流")
		}
		// 变体列表沿用同一源的凭证, 仅换 URL
		if body, _, err = c.fetchTextAuth(Source{URL: bestURI, Label: s.Label, Cookie: s.Cookie, Token: s.Token, Kind: s.Kind, Headers: s.Headers}); err != nil {
			return nil, err
		}
	}
	return parseHLS(body, s.URL)
}

// fetchText: GET 文本 (下载客户端, 带 UA; 30s 超时)。站点抓取用 (无源凭证)。
func (c *Client) fetchText(rawURL string) (string, string, error) {
	return c.fetchTextAuth(Source{URL: rawURL, Kind: "url"})
}

// fetchTextAuth: fetchText + 源凭证/站点认证头 (Cookie/Bearer/自定义头;
// 显式 UA 覆盖默认 UA —— applySourceAuth 语义)。
func (c *Client) fetchTextAuth(s Source) (string, string, error) {
	ctx, cancel := contextWithTimeout(30 * time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", userAgent)
	applySourceAuth(req, s)
	resp, err := c.dl.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", &HTTPError{Code: resp.StatusCode}
	}
	ct := resp.Header.Get("Content-Type")
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", "", err
	}
	return string(b), ct, nil
}

// hlsKeyCache: 段解密 key 缓存 (按 URI; 16 字节 AES-128)。
var hlsKeyCache = syncMapStringBytes{}

type syncMapStringBytes struct {
	m map[string][]byte
}

func (s *syncMapStringBytes) get(k string) ([]byte, bool) {
	hlsKeyMu.Lock()
	defer hlsKeyMu.Unlock()
	v, ok := s.m[k]
	return v, ok
}

func (s *syncMapStringBytes) put(k string, v []byte) {
	hlsKeyMu.Lock()
	defer hlsKeyMu.Unlock()
	if s.m == nil {
		s.m = map[string][]byte{}
	}
	// v0.35.5: 上限防泄漏 —— 长会话跨多站点缓存的 key 只增不删 (单条 16B
	// 级无感, 但无界); 超 256 条整体清空, key 可随时重拉, 语义无损。
	if len(s.m) >= 256 {
		s.m = map[string][]byte{}
	}
	s.m[k] = v
}

// defaultIV: HLS 默认 IV = 段序号 (128bit big-endian)。
func defaultIV(seq int64) string {
	return fmt.Sprintf("%032x", seq)
}

// fetchHLSKey: 下载并缓存解密 key (带源凭证 —— key URI 常与 m3u8 同源同保护)。
func (c *Client) fetchHLSKey(uri string, s Source) ([]byte, error) {
	if k, ok := hlsKeyCache.get(uri); ok {
		return k, nil
	}
	ks := s
	ks.URL = uri
	body, _, err := c.fetchTextAuth(ks)
	if err != nil {
		return nil, fmt.Errorf("拉取解密 key: %w", err)
	}
	// v0.24.1: 兼容两种形式 —— hex 文本 (len=32) 或原始 16 字节
	trimmed := strings.TrimSpace(body)
	if k, kerr := hexDecodeString(trimmed); kerr == nil && len(k) == 16 {
		hlsKeyCache.put(uri, k)
		return k, nil
	}
	if len(body) == 16 {
		raw := []byte(body)
		hlsKeyCache.put(uri, raw)
		return raw, nil
	}
	return nil, errors.New("解密 key 不是 16 字节")
}

var hlsKeyMu sync.Mutex

// contextWithTimeout: 独立 context (fetchText 不依赖任务 ctx)。
func contextWithTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

// hexDecodeString: hex 字符串 → 字节 (容忍空格/0x 前缀)。
func hexDecodeString(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(strings.ToLower(s), "0x")
	if len(s)%2 != 0 {
		return nil, errors.New("hex 长度不是偶数")
	}
	out := make([]byte, len(s)/2)
	for i := 0; i < len(out); i++ {
		hi, ok1 := hexVal(s[i*2])
		lo, ok2 := hexVal(s[i*2+1])
		if !ok1 || !ok2 {
			return nil, errors.New("非法 hex 字符")
		}
		out[i] = hi<<4 | lo
	}
	return out, nil
}

func hexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// decryptHLS: AES-128-CBC 解密段数据 (PKCS7 去填充; IV 缺省用段序号)。
func decryptHLS(data []byte, key []byte, ivHex string, seq int64) ([]byte, error) {
	if len(key) != 16 {
		return nil, errors.New("key 不是 16 字节")
	}
	ivb, err := hexDecodeString(ivHex)
	if err != nil || len(ivb) != 16 {
		ivb, _ = hexDecodeString(defaultIV(seq))
	}
	if len(data) == 0 || len(data)%16 != 0 {
		return nil, errors.New("密文长度不是 16 的倍数")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	mode := cipher.NewCBCDecrypter(block, ivb)
	out := make([]byte, len(data))
	mode.CryptBlocks(out, data)
	// PKCS7 去填充 (部分流不填充 —— 长度对不上就原样返回)
	if n := int(out[len(out)-1]); n > 0 && n <= 16 && len(out) >= n {
		pad := out[len(out)-n:]
		valid := true
		for _, b := range pad {
			if b != byte(n) {
				valid = false
				break
			}
		}
		if valid {
			out = out[:len(out)-n]
		}
	}
	return out, nil
}

// fetchHLSSegment: 下载一个媒体分段 (含自动解密; 源凭证/站点认证头随行)。
func (c *Client) fetchHLSSegment(ctx context.Context, seg hlsSegment, seq int64, s Source) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, seg.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	applySourceAuth(req, s)
	resp, err := c.dl.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return nil, &HTTPError{Code: resp.StatusCode}
	}
	// v0.25.4: 挂全局限速器 —— 旧版 HLS 分段绕过令牌桶, 开着限速 HLS
	// 照样满速跑。
	var body io.Reader = resp.Body
	if l := c.limiter.Load(); l != nil {
		body = &rateReader{r: resp.Body, l: l, ctx: ctx}
	}
	// v0.30.3: 与 Content-Length (若有) 交叉校验 —— 旧版 64MB LimitReader
	// 静默截断超长段, 产出播放到中段花屏的损坏文件且任务标"已完成"
	if resp.ContentLength > 64<<20 {
		return nil, fmt.Errorf("HLS 段超过 64MB 上限 (%d 字节), 拒绝下载", resp.ContentLength)
	}
	if resp.ContentLength > 0 {
		body = io.LimitReader(body, resp.ContentLength) // 超出声明长度的尾部视为 junk
	}
	data, err := io.ReadAll(io.LimitReader(body, 64<<20))
	if resp.ContentLength > 0 && int64(len(data)) != resp.ContentLength {
		return nil, fmt.Errorf("HLS 段短读 %d/%d", len(data), resp.ContentLength)
	}
	if err != nil {
		return nil, err
	}
	if seg.KeyURI != "" {
		key, kerr := c.fetchHLSKey(seg.KeyURI, s)
		if kerr != nil {
			return nil, kerr
		}
		iv := seg.IV
		if iv == "" {
			iv = defaultIV(seq)
		}
		data, err = decryptHLS(data, key, iv, seq)
		if err != nil {
			return nil, err
		}
	}
	return data, nil
}

func bgCtx() (c context.Context) { return context.Background() }
