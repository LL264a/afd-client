package engine

// ftpstub_test.go — 最小 FTP 服务器 (Go 版, 供 FTP 端到端测试用)。
//
// 支持: USER/PASS/TYPE/PASV/SIZE/REST/RETR/QUIT。
// 时序要点: 数据连接建立后**不发数据**, 等 RETR 命令到达才发 (否则客户端
// 还没发 RETR 就收到早到的数据 → 被丢, 表现为"下到 2/3 就断")。

import (
	"bufio"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeFTPServer struct {
	ln      net.Listener
	payload []byte
	cut     int // >0 = 传这么多字节后断 (短读模拟)

	mu          sync.Mutex
	dataSrv     net.Listener
	pendingConn net.Conn
	rest        int64
	restored    bool
}

func startFakeFTPSrv(t *testing.T, size int, cut int) *fakeFTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, size)
	for i := range payload {
		payload[i] = byte((i*7 + 13) & 0xff)
	}
	f := &fakeFTPServer{ln: ln, payload: payload, cut: cut}
	go f.serve()
	t.Cleanup(func() {
		ln.Close()
		f.mu.Lock()
		if f.dataSrv != nil {
			f.dataSrv.Close()
		}
		f.mu.Unlock()
	})
	return f
}

func (f *fakeFTPServer) addr() string { return f.ln.Addr().String() }

func (f *fakeFTPServer) serve() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.handle(c)
	}
}

func (f *fakeFTPServer) handle(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	send := func(s string) { c.Write([]byte(s + "\r\n")) }
	send("220 fake ftp ready")
	var pending net.Conn
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimSpace(line)
		up := strings.ToUpper(cmd)
		switch {
		case strings.HasPrefix(up, "USER"), strings.HasPrefix(up, "PASS"):
			send("230 ok")
		case strings.HasPrefix(up, "TYPE"):
			send("200 ok")
		case strings.HasPrefix(up, "SIZE"):
			send("213 " + strconv.Itoa(len(f.payload)))
		case strings.HasPrefix(up, "REST"):
			n, _ := strconv.ParseInt(strings.TrimSpace(cmd[4:]), 10, 64)
			f.mu.Lock()
			f.rest = n
			f.mu.Unlock()
			send("350 ok")
		case strings.HasPrefix(up, "PASV"):
			dsrv, derr := net.Listen("tcp", "127.0.0.1:0")
			if derr != nil {
				send("425 no")
				return
			}
			f.mu.Lock()
			f.dataSrv = dsrv
			f.mu.Unlock()
			go func() {
				dc, aerr := dsrv.Accept()
				if aerr != nil {
					return
				}
				f.mu.Lock()
				f.pendingConn = dc // 等 RETR 再发
				f.mu.Unlock()
			}()
			p := dsrv.Addr().(*net.TCPAddr).Port
			send(fmt.Sprintf("227 Entering Passive Mode (127,0,0,1,%d,%d)", p>>8, p&0xff))
		case strings.HasPrefix(up, "RETR"):
			send("150 opening data connection")
			// 客户端 Dial 返回 ≠ 服务器 accept 完成 —— RETR 可能先到, 等数据
			// 连接就绪再发 (否则客户端永远等, 表现为卡在 0 B)。
			for i := 0; i < 200; i++ {
				f.mu.Lock()
				pending = f.pendingConn
				f.mu.Unlock()
				if pending != nil {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if pending != nil {
				f.mu.Lock()
				off := f.rest
				cut := f.cut
				f.mu.Unlock()
				if off > int64(len(f.payload)) {
					off = int64(len(f.payload))
				}
				end := int64(len(f.payload))
				if cut > 0 && off+int64(cut) < end {
					end = off + int64(cut)
				}
				pending.Write(f.payload[off:end])
				pending.Close()
				pending = nil
			}
		case strings.HasPrefix(up, "QUIT"):
			send("221 bye")
			return
		default:
			send("500 unknown")
		}
	}
}
