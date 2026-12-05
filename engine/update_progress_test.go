package engine

// update_progress_test.go — 更新下载的进度回调契约。
//
// v0.37.7 修了「进度条件恒为假」的 bug (前端判断靠文案前缀, 而点击处写的
// 是 "发现新版 X — 下载中…")。这里锁住 Go 侧的契约: 回调必须被调用、字节数
// 单调递增、总量正确。

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestUpdateProgressCallbackFires(t *testing.T) {
	payload := make([]byte, 2*1024*1024) // 2MB
	for i := range payload {
		payload[i] = byte(i)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
		w.WriteHeader(200)
		w.Write(payload)
	}))
	defer srv.Close()

	dst := filepath.Join(t.TempDir(), "x.exe")
	var calls int
	var last int64
	var total int64
	var monotonic = true
	err := downloadVerified(srv.URL, dst, func(d, tot int64) {
		calls++
		if d < last {
			monotonic = false
		}
		last = d
		total = tot
	})
	// 验签会失败 (这不是签名文件) —— 但进度回调应该已经跑过了
	_ = err
	if calls == 0 {
		t.Fatal("进度回调一次都没被调用")
	}
	if !monotonic {
		t.Error("进度字节数不是单调递增")
	}
	if total != int64(len(payload)) {
		t.Errorf("总量不对: %d, 期望 %d", total, len(payload))
	}
	// v0.37.7: 收尾必须报满 —— 不补报的话最后不足 256KB 的尾巴不报,
	// 用户看到的进度永远停在 90% 上下然后直接跳到"下载完成"
	if last != int64(len(payload)) {
		t.Errorf("最后一次进度没报满: %d, 期望 %d (收尾补报失效)", last, len(payload))
	}
	t.Logf("进度回调 %d 次, 最后 %d/%d 字节", calls, last, total)
}

// 进度回调为 nil 时也不能 panic (下载要能正常进行)。
func TestUpdateProgressNilCallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("hello"))
	}))
	defer srv.Close()
	dst := filepath.Join(t.TempDir(), "x.exe")
	err := downloadVerified(srv.URL, dst, nil)
	if err == nil {
		t.Error("未签名文件应验签失败")
	}
	if _, serr := os.Stat(dst); serr == nil {
		t.Error("验签失败后不该留下 .new")
	}
	_ = context.Background()
}
