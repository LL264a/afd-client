package engine

// ftp.go — v0.24.0: FTP 客户端 (RFC 959 子集, 纯标准库 net/textproto)。
//
// 支持: 登录 (USER/PASS, 匿名兜底)、TYPE I、PASV 数据连接、SIZE 探测、
// REST 偏移 + RETR 下载。接入: Source kind="ftp" (URL
// ftp://user:pass@host:port/path) → 探测走 SIZE, 下载走 streamSource
// 分派 (单流; REST 支持服务端断点偏移)。
//
// 安全边界 (v0.33.0 备案, 遗留清单结论): FTP 协议**全程明文** —— 控制
// 通道的凭据与数据通道的文件字节都不加密 (协议固有, RFC 959 无 TLS;
// FTPS/SSH FTP 是另一套协议, 不在本客户端范围)。凭据 (URL 里的
// user:pass) 会出现在网络链路与服务端日志里, 且**随清单落盘** ——
// stripCredentials 只剥 afd 的 cookie/token; FTP 的凭据在 URL 内,
// 剥掉则重启后无法重新登录续传 (无凭据库可回挂), 故 URL 原样保留。
// 仅建议在内网/可信网络使用 FTP 源; 公网请走 HTTP(S) 源。

import (
	"fmt"
	"io"
	"net"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const ftpTimeout = 30 * time.Second

// ftpIdleTimeout: 数据连接空闲上限 (v0.25.4) —— 旧版数据连接裸 Read 无
// 任何 deadline, 服务端半死不活时 worker 永久挂死 (HTTP 路径有零字节
// 看门狗, FTP 没有)。每读到字节就续期: 慢而活着不误伤, 僵死 60s 必断。
const ftpIdleTimeout = 60 * time.Second

// idleConn: 带空闲超时的连接包装 (每次 Read 前刷新 deadline)。
type idleConn struct {
	net.Conn
}

func (c idleConn) Read(p []byte) (int, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(ftpIdleTimeout))
	return c.Conn.Read(p)
}

// ftpSession: 一个 FTP 控制会话 (登录态)。
type ftpSession struct {
	tp   *textproto.Conn
	conn net.Conn
	send func(format string, args ...interface{}) (int, string, error)
}

func ftpClose(s *ftpSession) {
	if s != nil && s.conn != nil {
		_, _, _ = s.send("QUIT")
		_ = s.conn.Close()
	}
}

// ftpDialLogin: 拨号 + 登录 + TYPE I。
func ftpDialLogin(ftpURL string) (*ftpSession, error) {
	u, err := url.Parse(ftpURL)
	if err != nil || u.Scheme != "ftp" || u.Host == "" {
		return nil, fmt.Errorf("不是有效的 ftp:// URL")
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		host += ":21"
	}
	conn, err := net.DialTimeout("tcp", host, ftpTimeout)
	if err != nil {
		return nil, fmt.Errorf("FTP 连接: %w", err)
	}
	// v0.30.3: 控制连接 30s 绝对 deadline (半死服务器: 接受 TCP 不回包 →
	// 旧版 banner/USER/PASS/QUIT 全部永久挂死, 任务永远卡 probing)。
	// RETR 数据流不走控制连接, 不受影响。
	conn.SetDeadline(time.Now().Add(30 * time.Second))
	tp := textproto.NewConn(conn)
	s := &ftpSession{tp: tp, conn: conn}
	s.send = func(format string, args ...interface{}) (int, string, error) {
		if err := tp.Writer.PrintfLine(format, args...); err != nil {
			return 0, "", err
		}
		return tp.ReadResponse(-1)
	}

	if code, _, err := tp.ReadResponse(-1); err != nil || code != 220 {
		ftpClose(s)
		return nil, fmt.Errorf("FTP 握手 (code=%d err=%v)", code, err)
	}
	user := u.User.Username()
	if user == "" {
		user = "anonymous"
	}
	pass, _ := u.User.Password()
	if pass == "" {
		pass = "afd-client@"
	}
	if code, _, err := s.send("USER %s", user); err != nil {
		ftpClose(s)
		return nil, fmt.Errorf("USER: %w", err)
	} else if code == 230 {
		// 免密服务器
	} else if code == 331 {
		if code, _, err := s.send("PASS %s", pass); err != nil || code != 230 {
			ftpClose(s)
			return nil, fmt.Errorf("登录失败 (code=%d)", code)
		}
	} else {
		ftpClose(s)
		return nil, fmt.Errorf("USER 被拒 (code=%d)", code)
	}
	if code, _, err := s.send("TYPE I"); err != nil || code != 200 {
		ftpClose(s)
		return nil, fmt.Errorf("TYPE I (code=%d err=%v)", code, err)
	}
	return s, nil
}

// ftpPasv: PASV → 数据连接 host:port。
func ftpPasv(s *ftpSession) (string, error) {
	code, msg, err := s.send("PASV")
	if err != nil || code != 227 {
		return "", fmt.Errorf("PASV (code=%d err=%v)", code, err)
	}
	i, j := strings.Index(msg, "("), strings.Index(msg, ")")
	if i < 0 || j <= i {
		i = strings.LastIndex(msg, " ")
		if i < 0 {
			return "", fmt.Errorf("PASV 解析: %s", msg)
		}
		msg = msg[i+1:]
	} else {
		msg = msg[i+1 : j]
	}
	parts := strings.Split(msg, ",")
	if len(parts) != 6 {
		return "", fmt.Errorf("PASV 段数: %s", msg)
	}
	nums := make([]int, 6)
	for k, p := range parts {
		v, e := strconv.Atoi(strings.TrimSpace(p))
		if e != nil {
			return "", fmt.Errorf("PASV 数字: %w", e)
		}
		nums[k] = v
	}
	return fmt.Sprintf("%d.%d.%d.%d:%d", nums[0], nums[1], nums[2], nums[3], nums[4]*256+nums[5]), nil
}

// ftpOpenData: 开数据连接并发出传输命令, 返回数据读端。
// 命令在 PASV 之后发 (标准时序), 150/125 = 传输开始。
func ftpOpenData(s *ftpSession, cmd string) (io.ReadCloser, error) {
	dataHost, err := ftpPasv(s)
	if err != nil {
		return nil, err
	}
	dconn, err := net.DialTimeout("tcp", dataHost, ftpTimeout)
	if err != nil {
		return nil, fmt.Errorf("数据连接: %w", err)
	}
	if code, _, err := s.send("%s", cmd); err != nil || (code != 150 && code != 125) {
		dconn.Close()
		return nil, fmt.Errorf("%s (code=%d err=%v)", cmd, code, err)
	}
	return idleConn{Conn: dconn}, nil // v0.25.4: 空闲超时防挂死
}

// ftpSize: SIZE 探测 (550 = 文件不存在/不支持)。
func ftpSize(ftpURL string) (int64, error) {
	s, err := ftpDialLogin(ftpURL)
	if err != nil {
		return 0, err
	}
	defer ftpClose(s)
	path := ftpPathOf(ftpURL)
	code, msg, err := s.send("SIZE %s", path)
	if err != nil || code != 213 {
		return 0, fmt.Errorf("SIZE (code=%d err=%v)", code, err)
	}
	return strconv.ParseInt(strings.TrimSpace(msg), 10, 64)
}

// ftpFetchRangeStream: RETR + REST 偏移, 流式读 [start, start+want) 经 w
// 交付 (v0.35.0 边拉边写 —— 旧版整段缓冲, 中断/暂停丢掉全部已拉字节,
// 与 v0.32.0 HTTP 流式改造不同根不同义)。返回已交付字节数 (中断时 > 0 =
// 部分进度, 调用方切成完成前缀); 短读包 errShortRead 保持与 HTTP 同分类。
func ftpFetchRangeStream(ftpURL string, start, want int64, w io.Writer) (int64, error) {
	s, err := ftpDialLogin(ftpURL)
	if err != nil {
		return 0, err
	}
	defer ftpClose(s)
	if start > 0 {
		if code, _, err := s.send("REST %d", start); err != nil || code != 350 {
			return 0, fmt.Errorf("REST (code=%d err=%v)", code, err)
		}
	}
	dconn, err := ftpOpenData(s, fmt.Sprintf("RETR %s", ftpPathOf(ftpURL)))
	if err != nil {
		return 0, err
	}
	defer dconn.Close()
	buf := make([]byte, 1<<20)
	var delivered int64
	for delivered < want {
		n, rerr := dconn.Read(buf)
		if n > 0 {
			if int64(n) > want-delivered {
				n = int(want - delivered)
			}
			if _, werr := w.Write(buf[:n]); werr != nil {
				return delivered, werr
			}
			delivered += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return delivered, rerr
		}
	}
	if delivered < want {
		return delivered, fmt.Errorf("%w: 短读 %d/%d", errShortRead, delivered, want)
	}
	return delivered, nil
}

// ftpStream: RETR 全量流 (单流模式用)。
func ftpStream(ftpURL string, w io.Writer, onProgress func(int64)) (int64, error) {
	s, err := ftpDialLogin(ftpURL)
	if err != nil {
		return 0, err
	}
	defer ftpClose(s)
	dconn, err := ftpOpenData(s, fmt.Sprintf("RETR %s", ftpPathOf(ftpURL)))
	if err != nil {
		return 0, err
	}
	defer dconn.Close()
	var total int64
	buf := make([]byte, 1<<20)
	for {
		n, rerr := dconn.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return total, werr
			}
			total += int64(n)
			if onProgress != nil {
				onProgress(int64(n))
			}
		}
		if rerr == io.EOF {
			return total, nil
		}
		if rerr != nil {
			return total, rerr
		}
	}
}

// ftpPathOf: URL 里的文件路径 (剥 scheme/凭据)。
func ftpPathOf(ftpURL string) string {
	u, err := url.Parse(ftpURL)
	if err != nil {
		return "/"
	}
	p := u.Path
	if p == "" || !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}
