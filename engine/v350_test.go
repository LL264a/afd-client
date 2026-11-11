package engine

// v350_test.go — v0.35.0 回归: 收尾批 (FTP 流式化 / States 减负 / 快修)。
//
//  1. FTP 抓取流式化: 部分交付保留 (与 HTTP 同不变量) + 短读分类
//  2. TaskDetail: 日志/段表按需取 (States 不再承载)
//  3. 206 缺 Content-Range 严守 (防错位写盘)
//  4. versionLess: dev/未知版本号不比 (开发构建不再永远报"有新版")
//  5. 导入清单 OutDir 越界跳过
//  6. 移除任务后 States 不再带 Chunks/Logs (轮询减负)

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- 假 FTP 服务器 (最小 RFC 959 子集: USER/PASS/TYPE/PASV/REST/RETR/SIZE) ---

type fakeFTP struct {
	ln       net.Listener
	payload  []byte
	rest     int64 // REST 偏移
	cutAfter int   // >0 = 传这么多字节后直接断连接 (短读/中断模拟)
	mu       sync.Mutex
}

func startFakeFTP(t *testing.T, payload []byte, cutAfter int) *fakeFTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeFTP{ln: ln, payload: payload, cutAfter: cutAfter}
	go f.serve()
	t.Cleanup(func() { ln.Close() })
	return f
}

func (f *fakeFTP) addr() string { return f.ln.Addr().String() }

func (f *fakeFTP) serve() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.handle(c)
	}
}

func (f *fakeFTP) handle(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	wr := bufio.NewWriter(c)
	send := func(s string) {
		wr.WriteString(s + "\r\n")
		wr.Flush()
	}
	send("220 fake ftp")
	var dataConn net.Conn
	defer func() {
		if dataConn != nil {
			dataConn.Close()
		}
	}()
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
			send(fmt.Sprintf("213 %d", len(f.payload)))
		case strings.HasPrefix(up, "REST"):
			var n int64
			fmt.Sscanf(cmd, "REST %d", &n)
			f.mu.Lock()
			f.rest = n
			f.mu.Unlock()
			send("350 ok")
		case strings.HasPrefix(up, "PASV"):
			dln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				send("425 no")
				return
			}
			addr := dln.Addr().(*net.TCPAddr)
			send(fmt.Sprintf("227 Entering Passive Mode (127,0,0,1,%d,%d)", addr.Port>>8, addr.Port&0xff))
			// 接受数据连接 (客户端连上后才发 150)
			go func() {
				dc, err := dln.Accept()
				if err != nil {
					dln.Close()
					return
				}
				f.mu.Lock()
				off := f.rest
				cut := f.cutAfter
				f.mu.Unlock()
				total := len(f.payload)
				if off > int64(total) {
					off = int64(total)
				}
				end := int64(total)
				if cut > 0 && off+int64(cut) < end {
					end = off + int64(cut)
				}
				dc.Write(f.payload[off:end])
				if cut > 0 && end < int64(total) {
					// 中途断: 直接关连接 (客户端读到 EOF 但字节不够)
					dc.Close()
					dln.Close()
					return
				}
				dc.Close()
				dln.Close()
			}()
		case strings.HasPrefix(up, "RETR"):
			if dataConn == nil {
				// 数据连接由 PASV 分支的 goroutine 处理; 这里先回 150
				send("150 ok")
				// 等数据连接建立并传输完毕 (客户端随后读 QUIT)
				time.Sleep(50 * time.Millisecond)
			} else {
				send("150 ok")
			}
		case strings.HasPrefix(up, "QUIT"):
			send("221 bye")
			return
		default:
			send("500 unknown")
		}
	}
}

// TestV350_FTPStreamKeepsPartial: FTP 抓取流式化 —— 传输中断时已交付
// 字节保留 (旧版整段缓冲, 中断全丢, 与 HTTP 流式不同根不同义)。
func TestV350_FTPStreamKeepsPartial(t *testing.T) {
	payload := bytes.Repeat([]byte{0x7E}, 64<<10)
	f := startFakeFTP(t, payload, 16<<10) // 只传 16KB 后断
	_ = f

	// 直接测流式读取函数 (不跑完整任务): 交付 16KB 后应报短读且已交付保留
	var got bytes.Buffer
	n, err := ftpFetchRangeStream("ftp://u:p@"+f.addr()+"/f.bin", 0, int64(len(payload)), &got)
	if err == nil {
		t.Fatal("短读应报错")
	}
	if !errors.Is(err, errShortRead) {
		t.Fatalf("错误 = %v, 期望 errShortRead (与 HTTP 同分类)", err)
	}
	if n != 16<<10 {
		t.Fatalf("已交付 = %d, 期望 %d (部分进度保留)", n, 16<<10)
	}
	if got.Len() != 16<<10 {
		t.Fatalf("写入器收到 %d 字节, 期望 %d", got.Len(), 16<<10)
	}
	if !bytes.Equal(got.Bytes(), payload[:16<<10]) {
		t.Fatal("已交付内容与源不符")
	}
}

// TestV350_FTPStreamFullRead: 完整传输 —— 交付字节数与内容都对。
func TestV350_FTPStreamFullRead(t *testing.T) {
	payload := bytes.Repeat([]byte{0x33}, 32<<10)
	f := startFakeFTP(t, payload, 0)
	var got bytes.Buffer
	n, err := ftpFetchRangeStream("ftp://u:p@"+f.addr()+"/f.bin", 0, int64(len(payload)), &got)
	if err != nil {
		t.Fatalf("ftpFetchRangeStream: %v", err)
	}
	if n != int64(len(payload)) {
		t.Fatalf("交付 = %d, 期望 %d", n, len(payload))
	}
	if !bytes.Equal(got.Bytes(), payload) {
		t.Fatal("内容与源不符")
	}
}

// TestV350_TaskDetailCarriesLogsAndChunks: 日志/段表经 TaskDetail 取;
// States 不再带这两块 (600ms 轮询减负)。
func TestV350_TaskDetailCarriesLogsAndChunks(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := bytes.Repeat([]byte{0x11}, 3<<20)
	srv := httptest.NewServer(&slowRangeServer{payload: payload, delay: 10 * time.Millisecond})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(srv.URL+"/d.bin", "", 2)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	waitStatus(t, m, id, "done")

	// States 不带 Chunks/Logs
	b, _ := json.Marshal(m.States())
	if strings.Contains(string(b), "\"chunks\"") {
		t.Fatal("States 不应再带 chunks (轮询减负)")
	}
	if strings.Contains(string(b), "\"logs\"") {
		t.Fatal("States 不应再带 logs (轮询减负)")
	}
	// TaskDetail 带二者
	dv := m.TaskDetail(id)
	if dv.ID != id {
		t.Fatalf("TaskDetail.ID = %q, 期望 %q", dv.ID, id)
	}
	if len(dv.Chunks) == 0 {
		t.Fatal("TaskDetail 应带段表")
	}
	if len(dv.Logs) == 0 {
		t.Fatal("TaskDetail 应带日志")
	}
	// 不存在的 id → 空壳不 panic
	if dv := m.TaskDetail("nope"); dv.ID != "nope" || len(dv.Logs) != 0 {
		t.Fatal("不存在的任务应返回空壳")
	}
}

// TestV350_206MissingContentRange: 206 缺 Content-Range → 拒绝 (无法
// 证明响应是请求的那一段; 按偏移写 = 错位损坏)。
func TestV350_206MissingContentRange(t *testing.T) {
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPartialContent) // 206 但无 Content-Range
		_, _ = w.Write(bytes.Repeat([]byte{0x01}, 100))
	}))
	defer hs.Close()

	cl := NewClient()
	cw := &countingWriter{}
	n, _, err := cl.fetchRange(context.Background(), Source{URL: hs.URL}, 0, 99, "", nil, 100, cw)
	if !errors.Is(err, errBadContentRange) {
		t.Fatalf("错误 = %v, 期望 errBadContentRange", err)
	}
	if n != 0 || cw.buf.Len() != 0 {
		t.Fatalf("守卫必须先于写出, delivered=%d written=%d", n, cw.buf.Len())
	}
}

// TestV350_VersionLessDev: dev/未知版本号不参与比较 (开发构建不再永远
// 报"有新版")。
func TestV350_VersionLessDev(t *testing.T) {
	if versionLess("dev", "v0.33.0") {
		t.Fatal("dev 不应小于正式版")
	}
	if versionLess("v0.33.0", "dev") {
		t.Fatal("正式版不应小于 dev")
	}
	if versionLess("v0.33.0", "v0.34.0") != true {
		t.Fatal("0.33.0 应小于 0.34.0")
	}
	if versionLess("v0.34.0", "v0.33.0") {
		t.Fatal("0.34.0 不应小于 0.33.0")
	}
	if versionLess("v0.34.0", "v0.34.0") {
		t.Fatal("同版本不应小于")
	}
}

// TestV350_ImportManifestOutDirEscape: 导入清单的 OutDir 越界 → 该条目
// 不导入 (旧版只挡 rel, 绝对 OutDir 照单全收)。校验点 = 外部导入入口。
func TestV350_ImportManifestOutDirEscape(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	dlRoot := m.DownloadDir()
	// 越界 OutDir (下载目录之外) + 合法 OutDir 各一条
	manifest := `[{"id":"esc1","name":"a.bin","out_dir":"C:\\Windows\\Temp","conns":2,"size":5,"sources":[{"url":"http://x/a.bin","label":"X","kind":"url"}]},
{"id":"ok1","name":"b.bin","out_dir":"` + strings.ReplaceAll(dlRoot, "\\", "\\\\") + `","conns":2,"size":5,"sources":[{"url":"http://x/b.bin","label":"X","kind":"url"}]}]`
	imp := filepath.Join(t.TempDir(), "imp.json")
	if err := os.WriteFile(imp, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	n, err := m.ImportTasksFrom(imp)
	if err != nil {
		t.Fatalf("ImportTasksFrom: %v", err)
	}
	if n != 1 {
		t.Fatalf("导入条数 = %d, 期望 1 (越界那条被跳过)", n)
	}
	if findTask(m.States(), "esc1") != nil {
		t.Fatal("OutDir 越界的条目不应被导入")
	}
	if findTask(m.States(), "ok1") == nil {
		t.Fatal("合法条目应导入")
	}
}
