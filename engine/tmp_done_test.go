package engine

// tmp_done_test.go — 临时: 复现"下载完成后任务从列表消失" (验收后即删)。
import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestTmpDoneTaskVisibility(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 8<<20)
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()
	m, _ := NewManager()
	dir := tmpDir(t)
	_ = m.SetDownloadDir(dir)

	id, err := m.StartURL(srv.URL+"/f.bin", dir, 4)
	if err != nil {
		t.Fatal(err)
	}
	// 轮询到完成
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		found := false
		st := ""
		for _, s := range m.States() {
			if s.ID == id {
				found, st = true, s.Status
			}
		}
		if found && st == "done" {
			t.Logf("完成瞬间: found=%v status=%s", found, st)
			goto after
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("30s 未完成")
after:
	// 完成后再观察 5 秒: 任务是否仍在 States() 里
	for i := 0; i < 5; i++ {
		time.Sleep(1 * time.Second)
		found, st := false, ""
		for _, s := range m.States() {
			if s.ID == id {
				found, st = true, s.Status
			}
		}
		t.Logf("完成+%ds: found=%v status=%s", i+1, found, st)
		if !found {
			t.Fatalf("完成 %d 秒后任务从 States() 消失!", i+1)
		}
	}
	// Settings/历史侧确认
	if len(m.History()) != 1 {
		t.Logf("历史条数: %d", len(m.History()))
	}
	t.Log("任务在引擎侧持续可见 ✓")
}
