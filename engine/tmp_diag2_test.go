package engine

// tmp_diag2_test.go — 临时: StartURL 链路诊断 (v0.30.3 后), 验收后即删。
import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestTmpDiag2(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	srv := httptest.NewServer(&multiRangeServer{payload: make([]byte, 8<<20)})
	m, _ := NewManager()
	_ = m.SetMaxConcurrent(1)
	id, err := m.StartURL(srv.URL+"/f.bin", "", 4)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		time.Sleep(time.Second)
		for _, s := range m.States() {
			if s.ID == id {
				t.Logf("%ds status=%s done=%d", i+1, s.Status, s.Done)
			}
		}
	}
	for _, s := range m.States() {
		if s.ID == id {
			for _, l := range s.Logs {
				t.Logf("  LOG %s", l)
			}
		}
	}
}
