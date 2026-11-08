package engine

// v240_test.go — v0.24.0 回归: HLS/m3u8 引擎 + FTP 客户端 + 自更新检查。

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
)

// hlsServer: 媒体级 m3u8 + AES-128 加密分段 (IV 用默认段序号)。
type hlsServer struct {
	segments [][]byte // 明文段
	key      []byte
}

func newHLSServer(n, segSize int) *hlsServer {
	key := make([]byte, 16)
	rand.Read(key)
	h := &hlsServer{key: key}
	for i := 0; i < n; i++ {
		s := make([]byte, segSize)
		rand.Read(s)
		h.segments = append(h.segments, s)
	}
	return h
}

func (h *hlsServer) encrypt(data []byte, seq int64) []byte {
	iv := make([]byte, 16)
	iv[15] = byte(seq)
	block, _ := aes.NewCipher(h.key)
	mode := cipher.NewCBCEncrypter(block, iv)
	padded := data
	if n := 16 - len(data)%16; n > 0 && n <= 16 {
		pad := make([]byte, n)
		for i := range pad {
			pad[i] = byte(n)
		}
		padded = append(append([]byte{}, data...), pad...)
	}
	out := make([]byte, len(padded))
	mode.CryptBlocks(out, padded)
	return out
}

func (h *hlsServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/list.m3u8", func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n")
		b.WriteString("#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n")
		for i := range h.segments {
			fmt.Fprintf(&b, "#EXTINF:4.0,\nseg%d.ts\n", i)
		}
		b.WriteString("#EXT-X-ENDLIST\n")
		_, _ = w.Write([]byte(b.String()))
	})
	mux.HandleFunc("/key.bin", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(h.key)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/seg") || !strings.HasSuffix(r.URL.Path, ".ts") {
			http.NotFound(w, r)
			return
		}
		i, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/seg"), ".ts"))
		// seg{N}.ts → 索引 N (生成侧从 0 起)
		if i < 0 || i >= len(h.segments) {
			http.NotFound(w, r)
			return
		}
		seq := int64(i)
		_, _ = w.Write(h.encrypt(h.segments[i], seq))
	})
	return mux
}

// absSegURL: m3u8 里的 segN.ts 是相对路径 —— handler 挂在根, URL = base + /segN
func (h *hlsServer) m3u8At(base string) string {
	return base + "/list.m3u8"
}

// TestV240_HLS: m3u8 任务下载 → AES 解密 → 按序拼接 = 明文全量一致。
func TestV240_HLS(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	hs := newHLSServer(6, 512*1024) // 6 段 × 512KB = 3MB
	srv := httptest.NewServer(hs.handler())
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.StartHLS(hs.m3u8At(srv.URL), "", "", 4, "")
	if err != nil {
		t.Fatalf("StartHLS: %v", err)
	}
	st := waitStatus(t, m, id, "done")
	if st.Proto != "HLS 下载" {
		t.Fatalf("proto = %q, 期望 HLS 下载", st.Proto)
	}
	// 拼接内容 = 明文段顺序连接
	var want []byte
	for _, s := range hs.segments {
		want = append(want, s...)
	}
	got, err := osReadFile(st.Path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("长度不符: got %d want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 字节不符 (AES 解密/按序写入错位)", i)
		}
	}
}

// TestV240_HLSMaster: 多码率主列表 → 自动选最高 BANDWIDTH 的流。
func TestV240_HLSMaster(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	hs := newHLSServer(3, 256*1024)
	base := ""
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-STREAM-INF:BANDWIDTH=400000\nlow.m3u8\n" +
				"#EXT-X-STREAM-INF:BANDWIDTH=4000000\nmedia.m3u8\n"))
		case "/media.m3u8":
			_, _ = w.Write([]byte(m3u8Body(hs, srvURL)))
		case "/low.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-ENDLIST\n")) // 空列表 (选错就会被发现)
		case "/key.bin":
			_, _ = w.Write(hs.key) // v0.24.1: master handler 缺 key 分支 (404 → 段下载全失败)
		default:
			// 段服务 (seg{N}.ts → 索引 N) —— 之前 default 直接 404, 段全拿不到
			if strings.HasPrefix(r.URL.Path, "/seg") {
				if i, e := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/seg"), ".ts")); e == nil && i >= 0 && i < len(hs.segments) {
					_, _ = w.Write(hs.encrypt(hs.segments[i], int64(i)))
					return
				}
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL
	base = srvURL
	_ = base

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.StartHLS(srv.URL+"/master.m3u8", "", "", 2, "")
	if err != nil {
		t.Fatalf("StartHLS: %v", err)
	}
	st := waitStatus(t, m, id, "done")
	var want []byte
	for _, s := range hs.segments {
		want = append(want, s...)
	}
	got, _ := osReadFile(st.Path)
	if len(got) != len(want) {
		t.Fatalf("应选最高码率流 (长度 %d != %d)", len(got), len(want))
	}
}

func m3u8Body(h *hlsServer, base string) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n")
	for i := range h.segments {
		fmt.Fprintf(&b, "#EXTINF:4.0,\n/seg%d.ts\n", i)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}

// TestV240_FTP: 手搓 FTP 客户端 ↔ 内嵌最小 FTP 服务端 (PASV+SIZE+RETR+REST)。
func TestV240_FTP(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 2<<20)
	rand.Read(payload)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveFakeFTP(conn, payload)
		}
	}()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURLAsAdvanced("ftp://anonymous:test@"+ln.Addr().String()+"/file.bin", "", "", 1, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, m, id, "done")
	got, _ := osReadFile(st.Path)
	if len(got) != len(payload) {
		t.Fatalf("长度不符: %d != %d", len(got), len(payload))
	}
	for i := 0; i < len(payload); i += 65536 {
		if got[i] != payload[i] {
			t.Fatalf("字节 %d 不符", i)
		}
	}
}

// serveFakeFTP: 最小 FTP 服务端 (220/331/230/200/227/213/350/150/226)。
func serveFakeFTP(conn net.Conn, payload []byte) {
	defer conn.Close()
	w := func(line string) { _, _ = conn.Write([]byte(line + "\r\n")) }
	w("220 fake-ftp ready")
	buf := make([]byte, 4096)
	var restOffset int64
	for {
		n, err := conn.Read(buf)
		if err != nil {
			return
		}
		line := strings.TrimSpace(string(buf[:n]))
		cmd := line
		arg := ""
		if i := strings.IndexByte(line, ' '); i > 0 {
			cmd, arg = line[:i], line[i+1:]
		}
		switch strings.ToUpper(cmd) {
		case "USER":
			w("331 ok")
		case "PASS":
			w("230 logged in")
		case "TYPE":
			w("200 ok")
		case "SIZE":
			w("213 " + itoa(len(payload)))
		case "REST":
			restOffset, _ = strconv.ParseInt(arg, 10, 64)
			w("350 ok")
		case "PASV":
			// 起一个假数据监听
			dl, _ := net.Listen("tcp", "127.0.0.1:0")
			addr := dl.Addr().(*net.TCPAddr)
			p := addr.Port
			w(fmt.Sprintf("227 Entering Passive Mode (127,0,0,1,%d,%d)", p/256, p%256))
			go func() {
				dconn, err := dl.Accept()
				if err != nil {
					return
				}
				defer dconn.Close()
				// 等到 RETR 命令到达后再发数据 (伪实现: 直接发)
				_, _ = dconn.Write(payload[restOffset:])
			}()
		case "RETR":
			// 数据已由 PASV goroutine 发出 (伪实现), 发 226
			w("150 ok")
			w("226 done")
		default:
			w("200 ok")
		}
	}
}

var _ = io.Discard

func osReadFile(p string) ([]byte, error) { return os.ReadFile(p) }


