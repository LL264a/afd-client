package engine

// http.go — HTTP 层: 面板请求 + 分段抓取。
//
// 两个传输层分开:
//   - 面板: 走面板自己的 TLS 终止与压缩, 但**必须有超时** —— 服务器挂住时
//     UI 会永久转圈 (v0.5.0 之前 http.Client 没有 Timeout)。
//   - 下载: 关闭透明压缩 + 大连接池, 见 newTransport 的注释。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// panelTimeout: 面板请求超时 (登录可能慢, 但不能无限等)。
	panelTimeout = 60 * time.Second
	// chunkTimeout: 单个分段的抓取上限 (响应头等待 + body 读完)。
	chunkTimeout = 15 * time.Minute
	// probeTimeout: 探测请求超时。
	probeTimeout = 20 * time.Second
)

// errRangeUnsupported: 服务器忽略了 Range 请求。
//
// 不能把整份响应按分段偏移写盘 —— 那会把文件开头写进文件中间, 内容直接
// 损坏。碰到这种服务器必须改走单流模式 (stream)。
var errRangeUnsupported = errors.New("服务器不支持分段下载 (Range)")

// errBadContentRange: 服务器回的 Content-Range 与请求的起点不一致。
// 重试没有意义 (服务器就是给错了), 直接失败 —— 否则会白等 20 多秒。
var errBadContentRange = errors.New("Content-Range 起点不符")

// errShortRead: 传输中途断开 (读到的字节少于分段长度)。
//
// 服务器写超时 (AFD 面板 WriteTimeout 60s) 下, 大段在慢链路上永远传不完 ——
// 这类错误可以靠**把段拆小**救回来 (见 task.splitChunk)。
var errShortRead = errors.New("传输中断")

// sideProbeAdmitRatio: 旁路探测的准入放宽比 —— 128KB 探测请求的固定开销
// (RTT/TLS/服务端调度探测) 占比远高于 8MB 分段, 同一条链路上探测样本天然
// 低估分段吞吐约一个数量级。目标探测速度 ≥ 入口速度/64 时, 准入一个真
// 分段用段对段数据复测 (之后由公平的 10x 规则管辖)。
// 实测校准: HK 探测 ≈0.1MB/s vs SZ 满速 25MB/s → 25/64≈0.39 → 仍被拒;
// 正常节点探测 ≫ 阈值 → 放行。
const sideProbeAdmitRatio = 64

// newTransport: 面板与下载各一份传输层。
//
//   - DisableCompression: 下载端必须拿**原始字节**。Go 默认会加
//     Accept-Encoding: gzip 并透明解压 —— 服务器若对文件做了 gzip, 解压后
//     的字节数与分段偏移不再对应, 落盘直接写坏文件。
//   - MaxIdleConnsPerHost: Go 默认 2 —— 每个分段都要重做一次 TCP+TLS
//     握手, 分段下载的吞吐会被握手吃掉。放大到 64。
func newTransport(disableCompression bool) *http.Transport {
	return &http.Transport{
		Proxy:                 proxyFunc(), // v0.23.0: 可配置 (空=环境变量/direct/URL)
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		DisableCompression:    disableCompression,
		ForceAttemptHTTP2:     true,
	}
}

// proxyFunc v0.23.0: 全局代理函数 (engine 启动时按 conf 设定; newTransport 引用)。
var proxyFuncVar = func() func(*http.Request) (*url.URL, error) { return http.ProxyFromEnvironment }

func proxyFunc() func(*http.Request) (*url.URL, error) { return proxyFuncVar() }

var (
	panelTransport = newTransport(false)
	dlTransport    = newTransport(true)
)

// innerClient: 面板 HTTP 客户端 (带当前会话)。
type innerClient struct {
	http *http.Client
	mu   sync.Mutex
	srv  Server // 当前会话 (cookie/token)
}

// Client: 面板 + 下载客户端。
type Client struct {
	inner *innerClient
	dl    *http.Client // 下载用 (不透明压缩, 无整体超时, 靠 ctx 兜底)

	// limiter: 全局限速器 (nil = 不限速)。atomic.Pointer 支持运行中热更换。
	limiter atomic.Pointer[RateLimiter]

	// hostSpeed: 各最终供数 host 的实测吞吐 EWMA (B/s)。键 = host:port。
	// 用于 302 自适应避让 —— 混合模式下服务端轮询无条件把一半连接指去
	// 慢节点, 客户端在跟随前按实测速度拒跟 (v0.8.7)。
	hostMu      sync.Mutex
	hostSpeed   map[string]*atomic.Int64
	sideProbing atomic.Bool // 旁路探测单飞闸 (同时最多一个 128KB 探测请求)

	// stallTimeout v0.16.0: 卡死看门狗阈值 —— socket 连续这么久零字节推进
	// 即判定连接僵死, cancel 掉走拆段/换源重试 (旧版要等 chunkTimeout 15
	// 分钟)。测的是"网络层零字节"而非速率: 限速再慢字节也在到, 不误伤。
	// 构造后只读 (测试里调低), NewClient 默认 30s。
	stallTimeout time.Duration
}

// setRateLimiter: 更换全局限速器 (nil = 不限速)。
func (c *Client) setRateLimiter(l *RateLimiter) { c.limiter.Store(l) }

// rateReader: 限速读 —— 每读到 n 字节就向全局令牌桶支付 n 字节配额。
// 读得越细限速越平滑; TCP/TLS 层按 ~16-32KB 交付, 已足够细。
type rateReader struct {
	r   io.Reader
	l   *RateLimiter
	ctx context.Context
}

func (rr *rateReader) Read(p []byte) (int, error) {
	n, err := rr.r.Read(p)
	if n > 0 {
		if werr := rr.l.Wait(rr.ctx, int64(n)); werr != nil {
			return n, werr
		}
	}
	return n, err
}

// rateWriter: 限速写封装 —— FTP 源的数据不走 HTTP reader (fetchRange/
// streamSource 的 rateReader 挂不上), 数据从控制流读出后经此落盘计量。
// v0.35.5: FTP 此前完全绕过全局限速 (限速开着 FTP 照样满速)。
type rateWriter struct {
	w   io.Writer
	l   *RateLimiter
	ctx context.Context
}

func (rw *rateWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		if werr := rw.l.Wait(rw.ctx, int64(len(p))); werr != nil {
			return 0, werr
		}
	}
	return rw.w.Write(p)
}

// NewClient: 创建客户端。
func NewClient() *Client {
	return &Client{
		inner:        &innerClient{http: &http.Client{Transport: panelTransport, Timeout: panelTimeout}},
		dl:           &http.Client{Transport: dlTransport},
		hostSpeed:    map[string]*atomic.Int64{},
		stallTimeout: 30 * time.Second,
	}
}

// stallReader: 包住 socket 读, 记录最后一个字节到达时刻 (看门狗的观测点)。
// 必须包在 rateReader **内侧** —— 限速器的等待发生在应用侧, 若在外侧量,
// 低速限速会被误判为卡死; 包在内侧量的才是"网络还在不在吐字节"。
type stallReader struct {
	r    io.Reader
	last atomic.Int64 // unix nanos; 0 值不会出现 (创建即初始化为当下)
}

func (sr *stallReader) Read(p []byte) (int, error) {
	n, err := sr.r.Read(p)
	if n > 0 {
		sr.last.Store(time.Now().UnixNano())
	}
	return n, err
}

// watchStall: 每 2s 巡检一次 —— 距最后字节超过 stallTimeout → cancel 读侧
// ctx, 阻塞中的 Read 立即解除 (错误 = context.Canceled, 归入短读分支,
// 走既有拆段/换源/吞吐衰减路径)。
func (c *Client) watchStall(wctx context.Context, cancel context.CancelFunc, sr *stallReader) {
	tk := time.NewTicker(2 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-wctx.Done():
			return
		case <-tk.C:
			if time.Since(time.Unix(0, sr.last.Load())) > c.stallTimeout {
				cancel()
				return
			}
		}
	}
}

// wrapStall: 给 body 套看门狗 —— 返回包装后的 reader。wctx/wcancel 必须
// 就是请求所挂的那对 (cancel 才能真正解除阻塞中的 Read); 调用方 defer
// 返回的 stop 收看门狗 goroutine。
func (c *Client) wrapStall(wctx context.Context, wcancel context.CancelFunc, body io.Reader) (io.Reader, func()) {
	sr := &stallReader{r: body}
	sr.last.Store(time.Now().UnixNano()) // 首字节也在管辖内 (连响应头后都卡也能救)
	go c.watchStall(wctx, wcancel, sr)
	return sr, func() { wcancel() }
}

// hostStat: 取 (或建) 某 host 的吞吐计数器。
func (c *Client) hostStat(host string) *atomic.Int64 {
	c.hostMu.Lock()
	defer c.hostMu.Unlock()
	st, ok := c.hostSpeed[host]
	if !ok {
		st = &atomic.Int64{}
		c.hostSpeed[host] = st
	}
	return st
}

// noteHostThroughput: 成功传输后更新 host 吞吐 EWMA (样本权重 1/4)。
func (c *Client) noteHostThroughput(host string, n int64, elapsed time.Duration) {
	if host == "" || n <= 0 || elapsed <= 0 {
		return
	}
	st := c.hostStat(host)
	sample := n * int64(time.Second) / int64(elapsed)
	for {
		old := st.Load()
		next := sample
		if old > 0 {
			next = old - old/4 + sample/4
		}
		if st.CompareAndSwap(old, next) {
			return
		}
	}
}

// decayHostThroughput: 传输中断 = host 太慢/抖动的证据, EWMA 减半。
func (c *Client) decayHostThroughput(host string) {
	if host == "" {
		return
	}
	st := c.hostStat(host)
	st.Store(st.Load() / 2)
}

func (c *Client) applyAuth(req *http.Request) {
	c.inner.mu.Lock()
	srv := c.inner.srv
	c.inner.mu.Unlock()
	applySourceAuth(req, Source{Cookie: srv.Cookie, Token: srv.Token})
}

// userAgent: 各镜像站 (清华/中科大等) 的 WAF 会封禁非浏览器 UA
// (Go-http-client 直接 403) —— 带浏览器 UA 前缀 + 客户端自标识尾巴,
// 既过风控又能让站长在日志里认出我们。
const userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36 AFD-Client/0.8"

// applySourceAuth: 给请求挂上源的凭证与 UA。
//
// afd 源必须把凭证放进 Cookie (服务端认 afd_session); 跨 host 重定向时
// Go 会剥掉 Authorization 与 Cookie —— 但 AFD 的 302 调度目标是带签名
// (xauth) 的 URL, 不依赖 cookie, 所以照常跟随。
func applySourceAuth(req *http.Request, s Source) {
	req.Header.Set("User-Agent", userAgent)
	if s.Cookie != "" {
		req.Header.Set("Cookie", s.Cookie)
	}
	if s.Token != "" {
		req.Header.Set("Authorization", "Bearer "+s.Token)
	}
	// v0.20.0 站点认证: 用户自定义头最后应用 (显式 UA/Cookie/Authorization
	// 覆盖上面所有默认 —— 用户显式配置优先于内置默认)。
	for k, v := range s.Headers {
		req.Header.Set(k, v)
	}
}

func (c *Client) setSession(s Server) {
	c.inner.mu.Lock()
	defer c.inner.mu.Unlock()
	c.inner.srv = s
}

func (c *Client) session() Server {
	c.inner.mu.Lock()
	defer c.inner.mu.Unlock()
	return c.inner.srv
}

// Login: 面板账号密码登录 → 捕获会话 cookie 与 24h token。
func (c *Client) Login(base, user, pass string) (Server, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		return Server{}, errors.New("面板地址必须以 http(s):// 开头")
	}
	u := base + "/api/web-auth/login"
	body := fmt.Sprintf(`{"username":%q,"password":%q}`, user, pass)
	req, err := http.NewRequest(http.MethodPost, u, strings.NewReader(body))
	if err != nil {
		return Server{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.inner.http.Do(req)
	if err != nil {
		return Server{}, err
	}
	defer resp.Body.Close()
	var lr struct {
		OK    bool   `json:"ok"`
		Token string `json:"token"`
	}
	// v0.35.5: 200 但 body 不是 JSON → 显式报错 —— 旧版静默吞掉, token
	// 缺失仅靠 cookie 续命 (中间盒劫持/反代异常时无从察觉)。非 200 的
	// 解析失败不拦截, 保住下方按状态码的报错语义。
	if derr := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&lr); derr != nil && resp.StatusCode == http.StatusOK {
		return Server{}, fmt.Errorf("登录响应解析失败 (HTTP %d): %v", resp.StatusCode, errText(derr))
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return Server{}, errors.New("用户名或密码错误")
	case resp.StatusCode == http.StatusTooManyRequests:
		return Server{}, errors.New("失败次数过多, 请稍后再试")
	case resp.StatusCode == http.StatusConflict:
		return Server{}, errors.New("该面板未配置登录账号")
	case resp.StatusCode != http.StatusOK:
		return Server{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var cookieVal string
	for _, ck := range resp.Cookies() {
		if ck.Name == sessionCookie {
			cookieVal = ck.Name + "=" + ck.Value
		}
	}
	if cookieVal == "" {
		return Server{}, errors.New("登录成功但未返回会话 cookie")
	}
	srv := Server{URL: base, User: user, Cookie: cookieVal, Token: lr.Token}
	c.setSession(srv)
	return srv, nil
}

// LogoutServer: 通知服务器撤销某台服务器的会话 (best-effort)。
func (c *Client) LogoutServer(srv Server) {
	if srv.URL == "" || srv.Cookie == "" {
		return
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(srv.URL, "/")+"/api/web-auth/logout", nil)
	if err != nil {
		return
	}
	req.Header.Set("Cookie", srv.Cookie)
	resp, err := c.inner.http.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

// PanelGet: 带当前会话的面板 GET (JSON)。
func (c *Client) PanelGet(path string, out interface{}) error {
	srv := c.session()
	return c.panelGetWith(srv, path, out)
}

// panelGetWith: 带指定服务器会话的面板 GET (JSON)。
func (c *Client) panelGetWith(srv Server, path string, out interface{}) error {
	b, err := c.panelGetRaw(srv, path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// panelGetRaw: 带指定服务器会话的面板 GET (原始字节)。
func (c *Client) panelGetRaw(srv Server, path string) ([]byte, error) {
	if srv.URL == "" {
		return nil, errors.New("未登录")
	}
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(srv.URL, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	applySourceAuth(req, Source{Cookie: srv.Cookie, Token: srv.Token})
	resp, err := c.inner.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &HTTPError{Code: resp.StatusCode}
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}

// panelPostJSON: 带指定服务器会话的面板 POST (JSON body)。
func (c *Client) panelPostJSON(srv Server, path string, body []byte) ([]byte, error) {
	if srv.URL == "" {
		return nil, errors.New("未登录")
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(srv.URL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	applySourceAuth(req, Source{Cookie: srv.Cookie, Token: srv.Token})
	resp, err := c.inner.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &HTTPError{Code: resp.StatusCode}
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

// HTTPError: 面板请求的非 200 响应。
type HTTPError struct{ Code int }

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d", e.Code) }

// errText: 把错误翻成人话 (UI 直接显示, 别甩 "HTTP 404" 给用户)。
func errText(err error) string {
	if err == nil {
		return "未知错误"
	}
	var he *HTTPError
	if errors.As(err, &he) {
		switch he.Code {
		case http.StatusUnauthorized:
			return "会话已过期, 请在设置里重新连接"
		case http.StatusForbidden:
			return "服务器拒绝访问 (内部目录或凭据文件不可下载)"
		case http.StatusNotFound:
			return "文件不存在 (可能已被删除或移动)"
		case http.StatusRequestedRangeNotSatisfiable:
			return "请求范围超出文件长度 (文件可能已变更)"
		case http.StatusTooManyRequests:
			return "服务器限流, 请稍后再试"
		case http.StatusBadGateway, http.StatusServiceUnavailable:
			return "服务器暂时不可用"
		}
		return fmt.Sprintf("HTTP %d", he.Code)
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "context deadline exceeded"):
		return "连接超时 (服务器未在时限内响应)"
	case strings.Contains(msg, "connection refused"):
		return "连不上服务器 (连接被拒绝)"
	case strings.Contains(msg, "no such host"):
		return "域名解析失败"
	case strings.Contains(msg, "certificate") || strings.Contains(msg, "tls:"):
		return "TLS 证书校验失败"
	}
	return msg
}

// --- 探测 -------------------------------------------------------------------

// probeResult: 单个下载源的探测结果。
type probeResult struct {
	size    int64  // 文件总长 (字节)
	rangeOK bool   // 服务器是否支持 Range (决定能否分段)
	name    string // Content-Disposition 文件名 (空 = 未知, 上层回退 URL 推断)
	// validator v0.25.4: 文件变更校验串 (ETag 优先, 回退 Last-Modified)。
	// IDM 断点续传的 If-Range 语义: 续传前两侧都有且不等 = 服务器文件
	// 已更换, 按旧偏移续写会拼出损坏文件 —— 断点作废重下。
	validator string
}

// responseValidator: 从响应头取变更校验串 (ETag 优先, 回退 Last-Modified)。
func responseValidator(h http.Header) string {
	if v := h.Get("ETag"); v != "" {
		return v
	}
	return h.Get("Last-Modified")
}

// contentDispositionName: 从 Content-Disposition 头取文件名 (取不到返回 "")。
// 支持 filename="x" 与 filename*=UTF-8”%E2%80%A6 (RFC 5987)。
func contentDispositionName(h string) string {
	if h == "" {
		return ""
	}
	lower := strings.ToLower(h)
	if i := strings.Index(lower, "filename*="); i >= 0 {
		v := h[i+len("filename*="):]
		if j := strings.Index(v, "''"); j >= 0 {
			v = v[j+2:]
			if dec, err := url.QueryUnescape(strings.TrimSpace(v)); err == nil {
				v = dec
			}
			v = strings.Trim(v, "\" ")
			if v != "" {
				return sanitizeFileName(v)
			}
		}
	}
	if i := strings.Index(lower, "filename="); i >= 0 {
		v := strings.TrimSpace(h[i+len("filename="):])
		v = strings.Trim(v, "\"")
		if k := strings.IndexAny(v, ";"); k >= 0 {
			v = strings.TrimSpace(v[:k])
		}
		if v != "" {
			return sanitizeFileName(v)
		}
	}
	return ""
}

// probeSource: 探测源的文件大小与 Range 支持能力。
//
// 判定顺序:
//
//	① HEAD + `Range: bytes=0-0` —— AFD 面板 (Go ServeFile) 会回 206, 一次
//	   拿到总长与能力;
//	② 若 HEAD 回了 200 (服务器对 HEAD 忽略 Range), 再用 GET + Range 确认 ——
//	   有的服务器只对 GET 支持 Range, 只看 HEAD 会误判成"不支持分段";
//	③ 都不行 → 纯 HEAD 兜底。
func (c *Client) probeSource(ctx context.Context, s Source) (probeResult, error) {
	// v0.24.0: FTP 源 — SIZE 探测 (REST 支持断点, rangeOK 视为真)
	if s.Kind == "ftp" || strings.HasPrefix(s.URL, "ftp://") {
		sz, ferr := ftpSize(s.URL)
		if ferr != nil {
			return probeResult{}, ferr
		}
		return probeResult{size: sz, rangeOK: true}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	if res, ok, err := c.probeHead(ctx, s); err == nil && ok {
		if res.rangeOK {
			return res, nil
		}
		if res2, ok2, err2 := c.probeGet(ctx, s); err2 == nil && ok2 {
			if res2.name == "" {
				res2.name = res.name
			}
			return res2, nil
		}
		return res, nil
	}
	if res, ok, err := c.probeGet(ctx, s); err == nil && ok {
		return res, nil
	}
	// ③ 纯 HEAD (不支持 HEAD+Range 的服务器)
	return c.probeHeadPlain(ctx, s)
}

func (c *Client) probeHead(ctx context.Context, s Source) (probeResult, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, s.URL, nil)
	if err != nil {
		return probeResult{}, false, err
	}
	applySourceAuth(req, s)
	req.Header.Set("Range", "bytes=0-0")
	resp, err := c.dl.Do(req)
	if err != nil {
		return probeResult{}, false, err
	}
	defer resp.Body.Close()
	name := contentDispositionName(resp.Header.Get("Content-Disposition"))
	val := responseValidator(resp.Header)
	switch resp.StatusCode {
	case http.StatusPartialContent:
		total := contentRangeTotal(resp.Header.Get("Content-Range"))
		if total <= 0 {
			return probeResult{}, false, fmt.Errorf("Content-Range 无总长")
		}
		return probeResult{size: total, rangeOK: true, name: name, validator: val}, true, nil
	case http.StatusOK:
		if resp.ContentLength <= 0 {
			return probeResult{}, false, fmt.Errorf("HEAD 无 Content-Length")
		}
		return probeResult{size: resp.ContentLength, rangeOK: false, name: name, validator: val}, true, nil
	}
	return probeResult{}, false, fmt.Errorf("HTTP %d", resp.StatusCode)
}

// probeHeadPlain: 纯 HEAD (不带 Range) —— 拿 Content-Length。
func (c *Client) probeHeadPlain(ctx context.Context, s Source) (probeResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, s.URL, nil)
	if err != nil {
		return probeResult{}, err
	}
	applySourceAuth(req, s)
	resp, err := c.dl.Do(req)
	if err != nil {
		return probeResult{}, err
	}
	defer resp.Body.Close()
	name := contentDispositionName(resp.Header.Get("Content-Disposition"))
	if resp.StatusCode != http.StatusOK {
		return probeResult{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength <= 0 {
		return probeResult{}, fmt.Errorf("响应无 Content-Length")
	}
	return probeResult{size: resp.ContentLength, rangeOK: false, name: name, validator: responseValidator(resp.Header)}, nil
}

// probeGet: GET + Range 探测 —— 权威判定 Range 支持。
func (c *Client) probeGet(ctx context.Context, s Source) (probeResult, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		return probeResult{}, false, err
	}
	applySourceAuth(req, s)
	req.Header.Set("Range", "bytes=0-0")
	resp, err := c.dl.Do(req)
	if err != nil {
		return probeResult{}, false, err
	}
	defer resp.Body.Close() // 200 时整份 body 直接丢弃, 不下载
	name := contentDispositionName(resp.Header.Get("Content-Disposition"))
	val := responseValidator(resp.Header)
	switch resp.StatusCode {
	case http.StatusPartialContent:
		total := contentRangeTotal(resp.Header.Get("Content-Range"))
		if total <= 0 {
			return probeResult{}, false, fmt.Errorf("Content-Range 无总长")
		}
		return probeResult{size: total, rangeOK: true, name: name, validator: val}, true, nil
	case http.StatusOK:
		if resp.ContentLength <= 0 {
			return probeResult{}, false, fmt.Errorf("响应无 Content-Length")
		}
		return probeResult{size: resp.ContentLength, rangeOK: false, name: name, validator: val}, true, nil
	}
	return probeResult{}, false, fmt.Errorf("HTTP %d", resp.StatusCode)
}

// contentRangeTotal: 从 `bytes 0-0/12345` 取总长 (取不到返回 -1)。
func contentRangeTotal(h string) int64 {
	i := strings.LastIndex(h, "/")
	if i < 0 {
		return -1
	}
	tail := strings.TrimSpace(h[i+1:])
	if tail == "*" {
		return -1
	}
	v, err := strconv.ParseInt(tail, 10, 64)
	if err != nil {
		return -1
	}
	return v
}

// contentRangeStart: 从 `bytes 0-0/12345` 取起点 (取不到返回 -1)。
func contentRangeStart(h string) int64 {
	if !strings.HasPrefix(h, "bytes ") {
		return -1
	}
	rest := strings.TrimSpace(h[len("bytes "):])
	dash := strings.Index(rest, "-")
	if dash <= 0 {
		return -1
	}
	v, err := strconv.ParseInt(rest[:dash], 10, 64)
	if err != nil {
		return -1
	}
	return v
}

// --- 抓取 -------------------------------------------------------------------

// errDispatchPinned: 已锁定入口节点, 但面板把这次请求 302 到了其它节点。
// 上层应换一次请求重试 (服务端轮询计数已前进, 下一发大概率命中入口),
// 不计源失败 —— 这是用户主动的偏好, 不是源故障。
var errDispatchPinned = errors.New("调度目标已避让 (锁定入口/实测远慢)")

// sourceHostOf: 从 Location / URL 字符串里取 host (解析失败返回 "")。
func sourceHostOf(raw string) string {
	if raw == "" {
		return ""
	}
	if u, err := url.Parse(raw); err == nil {
		return u.Host
	}
	return ""
}

// redirectClient: 返回用于单次抓取的 client。两层重定向控制:
//
//  1. 硬锁定 (pinHost 非空, 设置「锁定入口节点」): Location host ≠ pinHost
//     一律拒跟 —— 用户显式偏好, 无条件生效。
//  2. 自适应避让 (v0.8.7, 始终开启): 混合模式下服务端轮询**无条件**把
//     一半连接指去集群其它节点, 单源任务也会被慢节点拖死 (实测 SZ
//     25MB/s / HK 跨境 0.3MB/s, 任务整体被拖到 0.07MB/s)。按 hostSpeed
//     的实测吞吐判断: 目标 host 比来源 host 差一个数量级 (或尚无样本)
//     时拒跟。
//
// 拒跟 = ErrUseLastResponse, 停在 302 响应本身 —— 只耗一次请求头, 不拉 body。
// 被拒目标的测速由 maybeSideProbe 旁路完成 (v0.8.8): 主管道永不下载慢节
// 点的字节, 慢节点恢复由 128KB 小请求发现。
func (c *Client) redirectClient(pinHost string, blocked map[string]bool) *http.Client {
	cl := *c.dl
	cl.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL == nil {
			return nil
		}
		if pinHost != "" && req.URL.Host != pinHost {
			return http.ErrUseLastResponse
		}
		// v0.19.0 任务级禁用: 302 指向被禁节点立刻拒跟 (重连入口另挑;
		// runChunk 对该错误不罚源, 与锁定入口同款路径)。
		if blocked[req.URL.Host] {
			return http.ErrUseLastResponse
		}
		// 自适应: via[0] = 原始请求 (入口 host), req = 重定向目标 host
		if pinHost == "" && len(via) > 0 && via[0].URL != nil && req.URL.Host != via[0].URL.Host {
			origin := c.hostStat(via[0].URL.Host).Load()
			target := c.hostStat(req.URL.Host).Load()
			if origin > 0 {
				switch {
				case target == 0:
					// 还没有目标样本 (探测在飞/失败衰减到 0) → 保守拒跟
					return http.ErrUseLastResponse
				case target*10 < origin && target < origin/sideProbeAdmitRatio:
					// 目标比入口差一个数量级, 且连 128KB 探测都慢于
					// "入口速度 ÷ 段/探测大小比" → 确认是烂节点, 拒跟
					return http.ErrUseLastResponse
				}
				// target*10 >= origin: 段对段公平比较, 快节点 → 跟随
				// origin/64 <= target < origin/10: 探测样本固有低估 (128KB
				// 请求的固定开销占比高), 准入一个真分段用段对段数据复测
			}
		}
		return nil
	}
	return &cl
}

// maybeSideProbe: 旁路测速 —— 128KB 小请求探一下被拒目标节点当前的吞吐,
// 异步单飞 (同时最多一个), 主管道 worker 零阻塞。v0.8.7 的探测方式是
// 放行一个真分段, 慢节点上一个段挂 13 秒还连累拆段级联 —— 全砍掉。
// 探测成功刷新 hostSpeed (慢节点恢复后 redirects 自动放行, 混合回归);
// 失败/超时衰减。
func (c *Client) maybeSideProbe(loc string, blocked map[string]bool) {
	if blocked[sourceHostOf(loc)] {
		return // 被任务禁用的节点: 不探测不惦记
	}
	if loc == "" || !c.sideProbing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer c.sideProbing.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, loc, nil)
		if err != nil {
			return
		}
		req.Header.Set("Range", "bytes=0-131071") // 128KB 探测样本
		start := time.Now()
		resp, err := c.dl.Do(req)
		if err != nil {
			c.decayHostThroughput(sourceHostOf(loc))
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
			return
		}
		host := ""
		if resp.Request != nil && resp.Request.URL != nil {
			host = resp.Request.URL.Host
		}
		n, _ := io.Copy(io.Discard, io.LimitReader(resp.Body, 132000))
		c.noteHostThroughput(host, n, time.Since(start))
	}()
}

// fetchRange: 抓一个分段 [start, end], 边拉边写 (v0.32.0 流式改造)。
//
// 数据经 w 逐块交付, 不再整段缓冲 —— 旧版 8 连接 × 16MB 段 = 128MB 内存
// 峰值, 且超时/短读时已拉的字节随缓冲一起丢弃。流式后传输中断时已写盘
// 的字节由调用方切成完成前缀保留 (见 runChunk / splitProgressPrefix),
// 段大小也可以放大到 64MB+ (每请求固定开销占比趋零)。
// 返回 delivered = 已成功交付给 w 的字节数 (中断时 > 0 = 部分进度)。
//
// 只认 206: 服务器回 200 说明它忽略了 Range, 把整份 body 按偏移写盘会
// 写坏文件 —— 这种情况返回 errRangeUnsupported, 由上层改走单流。
// pinHost 非空 = 锁定入口节点 (见 redirectClient)。
func (c *Client) fetchRange(ctx context.Context, s Source, start, end int64, pinHost string, blocked map[string]bool, expectTotal int64, w io.Writer) (int64, string, error) {
	// v0.24.0: FTP 源 — REST 偏移 + RETR (服务端断点)。
	// v0.35.0: 流式化 (与 HTTP 同不变量: 中断时已交付字节计入 delivered,
	// runChunk 切完成前缀, FTP 部分进度不再丢失)。
	if s.Kind == "ftp" || strings.HasPrefix(s.URL, "ftp://") {
		want := end - start + 1
		// v0.35.5: FTP 挂全局限速桶 (数据不走 HTTP reader, rateReader
		// 够不着 —— 经 rateWriter 落盘前计量, ctx 取消即断)
		dst := w
		if l := c.limiter.Load(); l != nil {
			dst = &rateWriter{w: w, l: l, ctx: ctx}
		}
		delivered, ferr := ftpFetchRangeStream(s.URL, start, want, dst)
		if ferr != nil {
			return delivered, sourceHostOf(s.URL), ferr
		}
		return delivered, sourceHostOf(s.URL), nil
	}
	// v0.16.0 卡死看门狗: 请求挂在可取消的 wctx 上, socket 零字节推进超过
	// stallTimeout 即 cancel —— 旧版这种"活死"连接要挂满 chunkTimeout 15 分钟。
	wctx, wcancel := context.WithCancel(ctx)
	defer wcancel()
	req, err := http.NewRequestWithContext(wctx, http.MethodGet, s.URL, nil)
	if err != nil {
		return 0, "", err
	}
	applySourceAuth(req, s)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	fetchStart := time.Now()
	resp, err := c.redirectClient(pinHost, blocked).Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusFound {
		loc := resp.Header.Get("Location")
		if pinHost == "" {
			// 旁路测速: 主管道不碰这个节点, 但要盯它的恢复。
			// 硬锁定时不发 —— 锁定语义 = 与其它节点零流量接触。
			c.maybeSideProbe(loc, blocked)
		}
		return 0, sourceHostOf(loc), errDispatchPinned
	}

	host := ""
	if resp.Request != nil && resp.Request.URL != nil {
		host = resp.Request.URL.Host
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
	case http.StatusOK:
		// v0.21.1 B2 怪癖: Backblaze B2 对"从 0 覆盖全文件"的 Range 请求
		// 直接回 200 整份 (中间段才 206) —— 小于 chunkSize 的文件恰好全中。
		// start==0 时 200 的 body 从 0 开始、长度即段长, 内容与段完全等价,
		// 直接当段数据收 (下方 Content-Length/ReadFull 校验兜底);
		// start>0 的 200 = 服务器真的忽略 Range, 按偏移写会写坏文件 → 拒绝。
		if start != 0 {
			return 0, host, errRangeUnsupported
		}
		// v0.34.0: 200 整份没有 Content-Range, 下方的总长漂移守卫够不着
		// —— 用 Content-Length 补上, 防 302 调度到的节点副本已变更时
		// 拼出前半新后半旧的损坏文件 (v0.31.0 守卫的漏网分支)。
		if expectTotal > 0 && resp.ContentLength > 0 && resp.ContentLength != expectTotal {
			return 0, host, fmt.Errorf("%w: 文件总长漂移 期望 %d 实得 %d (源副本已变更)", errBadContentRange, expectTotal, resp.ContentLength)
		}
	default:
		return 0, host, &HTTPError{Code: resp.StatusCode}
	}
	// 服务器给的起点必须与我们请求的一致, 否则偏移错位 = 内容损坏。
	cr := resp.Header.Get("Content-Range")
	if cr != "" {
		if got := contentRangeStart(cr); got >= 0 && got != start {
			return 0, host, fmt.Errorf("%w: 期望 %d 实得 %d", errBadContentRange, start, got)
		}
		// v0.31.0: 运行中副本漂移守卫 —— 302 把段调度到另一台节点, 该节点
		// 副本被替换成不同大小 (集群降级常态) → 起点正确但总长不同, 旧版
		// 无人检查, 版本混杂的损坏文件静默落盘。
		if expectTotal > 0 {
			if total := contentRangeTotal(cr); total > 0 && total != expectTotal {
				return 0, host, fmt.Errorf("%w: 文件总长漂移 期望 %d 实得 %d (源副本已变更)", errBadContentRange, expectTotal, total)
			}
		}
	} else if resp.StatusCode == http.StatusPartialContent {
		// v0.35.0: 206 必须带 Content-Range (RFC 7233 强制) —— 缺了就无法
		// 证明响应确实是请求的那一段; 有些服务器对 Range 回 206 + 整份
		// body, 按 start 偏移写 = 文件错位损坏。旧版只在"带了但不对"时拦。
		return 0, host, fmt.Errorf("%w: 206 响应缺 Content-Range (无法确认字节区间)", errBadContentRange)
	}
	want := end - start + 1
	// 看门狗观测点在限速器内侧 (socket 层) —— 见 stallReader 注释。
	stallR, stopWatch := c.wrapStall(wctx, wcancel, resp.Body)
	defer stopWatch()
	var body io.Reader = stallR
	if l := c.limiter.Load(); l != nil {
		body = &rateReader{r: stallR, l: l, ctx: wctx}
	}
	// v0.32.0: 1MB 流式循环替代整段 ReadFull —— 8 连接峰值内存 128MB → 8MB,
	// 且中断时已交付字节计入 delivered (部分进度)。
	buf := make([]byte, 1<<20)
	var delivered int64
	for delivered < want {
		nr, rerr := body.Read(buf)
		if nr > 0 {
			if int64(nr) > want-delivered {
				// 200 怪癖兜底 (start==0 回整份): body 可能超出段长, 截到段尾
				nr = int(want - delivered)
			}
			if _, werr := w.Write(buf[:nr]); werr != nil {
				return delivered, host, werr
			}
			delivered += int64(nr)
		}
		if rerr == nil {
			continue
		}
		if rerr == io.EOF {
			break
		}
		// v0.30.4: 保留取消/超时身份 (双 %w) —— Pause 取消在途请求时,
		// runChunk 的 pausedByUser 分支靠 errors.Is(err, context.Canceled)
		// 识别; 旧版折叠进 errShortRead 后身份丢失 → 暂停被当成传输失败,
		// 触发拆段 + 源速率减半 (一次暂停摧毁大段红利且持久退化)。
		c.decayHostThroughput(host)
		if errors.Is(rerr, context.Canceled) && !errors.Is(rerr, context.DeadlineExceeded) {
			// 用户暂停的取消: 原样上抛 (paused 分支收尾), 不拆段不罚速
			return delivered, host, rerr
		}
		return delivered, host, fmt.Errorf("%w: 短读 %d/%d (%w)", errShortRead, delivered, want, rerr)
	}
	if delivered < want {
		// 服务器干净 EOF 但没给够字节 = 传输被提前掐断 (IDM 同款: 不许把
		// 半截当完整) —— 归入短读走拆段/换源。
		c.decayHostThroughput(host)
		return delivered, host, fmt.Errorf("%w: 短读 %d/%d", errShortRead, delivered, want)
	}
	c.noteHostThroughput(host, delivered, time.Since(fetchStart))
	return delivered, host, nil
}

// isTransferError: 是否属于"传输中断"类错误 (可拆小重试)。
//
// 与 HTTP 状态码错误区分开: 404/403 拆小也没用, 直接换源/报错。
func isTransferError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errShortRead) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	// http.Transport 的 "server closed idle connection" 之类没有类型化错误
	msg := err.Error()
	return strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "unexpected EOF") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "server closed") ||
		strings.Contains(msg, "connection refused")
}

// streamSource: 单流下载 (服务器不支持 Range 时的降级路径)。
//
// 逐块写盘 + 回调进度; 服务器不支持 Range 就没有断点续传 —— 中途断了
// 只能从头再来。
func (c *Client) streamSource(ctx context.Context, s Source, w io.Writer, onProgress func(int64), pinHost string, blocked map[string]bool) (int64, string, error) {
	// v0.24.0: FTP 源分派 (单流, REST 支持服务端断点)
	if strings.HasPrefix(s.URL, "ftp://") {
		// v0.35.5: FTP 挂全局限速桶 (同 fetchRange)
		dst := w
		if l := c.limiter.Load(); l != nil {
			dst = &rateWriter{w: w, l: l, ctx: ctx}
		}
		n, ferr := ftpStream(s.URL, dst, onProgress)
		return n, "", ferr
	}
	// v0.16.0 卡死看门狗 (同 fetchRange)。
	wctx, wcancel := context.WithCancel(ctx)
	defer wcancel()
	req, err := http.NewRequestWithContext(wctx, http.MethodGet, s.URL, nil)
	if err != nil {
		return 0, "", err
	}
	applySourceAuth(req, s)
	streamStart := time.Now()
	resp, err := c.redirectClient(pinHost, blocked).Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusFound {
		loc := resp.Header.Get("Location")
		if pinHost == "" {
			c.maybeSideProbe(loc, blocked)
		}
		return 0, sourceHostOf(loc), errDispatchPinned
	}
	host := ""
	if resp.Request != nil && resp.Request.URL != nil {
		host = resp.Request.URL.Host
	}
	if resp.StatusCode != http.StatusOK {
		return 0, host, &HTTPError{Code: resp.StatusCode}
	}
	buf := make([]byte, 1<<20)
	// 看门狗观测点在限速器内侧 (socket 层) —— 见 stallReader 注释。
	stallR, stopWatch := c.wrapStall(wctx, wcancel, resp.Body)
	defer stopWatch()
	var body io.Reader = stallR
	if l := c.limiter.Load(); l != nil {
		body = &rateReader{r: stallR, l: l, ctx: wctx}
	}
	var total int64
	for {
		n, rerr := body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return total, host, werr
			}
			total += int64(n)
			if onProgress != nil {
				onProgress(int64(n))
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			c.decayHostThroughput(host)
			return total, host, rerr
		}
	}
	// v0.35.5: 短收守卫 (对齐 fetchRange 的 delivered<want 检查) —— 服务器
	// 声明了 Content-Length 却少给字节, 不许把半截当完整 (单流降级任务
	// t.size=0 时, 调用方的短收校验够不着这里)。实测: 优雅 FIN 提前断开时
	// Go 客户端 body.Read 已回 unexpected EOF (上方错误路径兜底), 本检查
	// 是对干净 EOF 残留路径的显式封口。gzip 自动解压时 transport 把 CL 抹
	// 成 -1 (长度跨编码不可比), Uncompressed 响应跳过。
	if resp.ContentLength > 0 && !resp.Uncompressed && total != resp.ContentLength {
		c.decayHostThroughput(host)
		return total, host, fmt.Errorf("%w: 单流短收 %d/%d (Content-Length 不符)", errShortRead, total, resp.ContentLength)
	}
	c.noteHostThroughput(host, total, time.Since(streamStart))
	return total, host, nil
}

// ---- v0.25.0 站点抓取 ----

// scrapePageLinks: 抓网页 HTML, 提取全部 href/src 链接 (绝对化+去重)。
func (c *Client) scrapePageLinks(pageURL string) ([]string, error) {
	body, _, err := c.fetchText(pageURL)
	if err != nil {
		return nil, err
	}
	re := regexp.MustCompile(`(?i)(?:href|src)\s*=\s*["']([^"'#]+)["']`)
	seen := map[string]bool{}
	var out []string
	for _, m := range re.FindAllStringSubmatch(body, -1) {
		u := absURL(pageURL, strings.TrimSpace(m[1]))
		if u == "" || seen[u] || !strings.HasPrefix(u, "http") {
			continue // javascript:/mailto:/data: 等伪协议与锚点排除
		}
		seen[u] = true
		out = append(out, u)
	}
	return out, nil
}
