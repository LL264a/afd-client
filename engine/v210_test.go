package engine

// v210_test.go — v0.21.1 回归: Backblaze B2 的 Range 怪癖。
//
// B2 行为 (实测 f004.backblazeb2.com): Range 从 0 开始且覆盖到文件末尾
// → 200 整份; 其余 Range (含 HEAD+Range) → 206。旧客户端把 200 一律判
// "不支持分段" → 小于 chunkSize 的文件 (单段恰好覆盖全文件) 全部失败。
// 修复: start==0 的 200 body 与段内容完全等价, 直接收; start>0 的 200
// 仍拒绝 (真忽略 Range, 按偏移写会写坏)。

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// b2QuirkServer: 模拟 B2 的 Range 语义。
type b2QuirkServer struct{ payload []byte }

func (b *b2QuirkServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	total := int64(len(b.payload))
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", http.StatusText(200)) // 占位防误用
		w.Header().Set("Content-Length", itoa(int(total)))
		w.Header().Set("Accept-Ranges", "bytes")
		return
	}
	start, end := int64(0), total-1
	covered := false
	if rng := r.Header.Get("Range"); strings_hasPrefix(rng, "bytes=") {
		var s, e int64
		if _, err := fmtSscanf(rng, "bytes=%d-%d", &s, &e); err == nil {
			start, end = s, e
			if start == 0 && end >= total-1 {
				covered = true // B2: 从 0 覆盖到末尾 → 200 整份
			}
		}
	}
	if start >= total {
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if end >= total {
		end = total - 1
	}
	if covered {
		w.Header().Set("Content-Length", itoa(int(total)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(b.payload)
		return
	}
	w.Header().Set("Content-Range", "bytes "+itoa(int(start))+"-"+itoa(int(end))+"/"+itoa(int(total)))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(b.payload[start : end+1])
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

func strings_hasPrefix(s, p string) bool { return len(s) >= len(p) && s[:len(p)] == p }

func fmtSscanf(s, f string, args ...interface{}) (int, error) {
	return fmt.Sscanf(s, f, args...)
}

// TestV210_B2Quirk_SingleChunk: 2MB 文件 < 8MB 段 → 单段请求覆盖全文件
// → B2 回 200 → 旧版失败, 新版正常完成且内容逐字节正确。
func TestV210_B2Quirk_SingleChunk(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 2<<20)
	rand.Read(payload)
	srv := httptest.NewServer(&b2QuirkServer{payload: payload})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(srv.URL+"/f.jpg", "", 4)
	if err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, m, id, "done")
	sum := sha256.Sum256(payload)
	if st.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("内容不符: got %s", st.SHA256)
	}
}

// TestV210_B2Quirk_MultiChunk: 4MB 文件 1MB 分段 → 段 0 未到末尾走 206、
// 中间段 206、若末段 start>0 也是 206 —— 混合路径全部正确落盘。
func TestV210_B2Quirk_MultiChunk(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 4<<20)
	rand.Read(payload)
	srv := httptest.NewServer(&b2QuirkServer{payload: payload})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetChunkMB(1); err != nil {
		t.Fatal(err)
	}
	id, err := m.StartURL(srv.URL+"/f.jpg", "", 4)
	if err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, m, id, "done")
	sum := sha256.Sum256(payload)
	if st.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("内容不符: got %s", st.SHA256)
	}
}
