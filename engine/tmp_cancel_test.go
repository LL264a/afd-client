package engine

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

// 最小实验: fetchRange 在限速读中途被 pauseHandle.cancel 取消, 是否立即返回?
func TestTmpCancelMidFetch(t *testing.T) {
	payload := make([]byte, 8<<20)
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()
	m, _ := NewManager()
	rl := NewRateLimiter(1 << 20)
	m.cl.setRateLimiter(rl)

	ctx, cancel := context.WithTimeout(context.Background(), chunkTimeout)
	ph := &pauseHandle{cancel: cancel}
	defer func() { cancel() }()

	start := time.Now()
	type res struct {
		n   int
		err error
	}
	done := make(chan res, 1)
	go func() {
		data, _, err := m.cl.fetchRange(ctx, Source{URL: srv.URL + "/f.bin", Kind: "url"}, 0, 8<<20-1, "", nil)
		l := m.cl.limiter.Load()
		t.Logf("fetch 返回: n=%d limiter挂载=%v err=%v", len(data), l != nil, err)
		done <- res{len(data), err}
	}()

	time.Sleep(700 * time.Millisecond) // 让它读 ~700KB (限速中)
	ph.cancel()                        // 模拟 Pause 的取消
	select {
	case r := <-done:
		t.Logf("取消后 %v 返回: n=%d err=%v canceled=%v", time.Since(start).Round(time.Millisecond), r.n, r.err, r.err == context.Canceled)
		if time.Since(start) < 2*time.Second {
			t.Logf("OK: 取消立即中断了在途 fetch")
		} else {
			t.Errorf("取消后 fetch 仍跑了很久 — 暂停即断流失效")
		}
	case <-time.After(5 * time.Second):
		t.Errorf("取消后 5s fetch 仍未返回 — 完全无效")
	}
}
