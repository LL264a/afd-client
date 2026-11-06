package engine

// v160_real_test.go — 双端真实联调 (环境变量门控, 默认跳过)。
//
//	AFD_REAL_E2E=1 AFD_REAL_E2E_BASE=http://127.0.0.1:18777 \
//	AFD_REAL_E2E_USER=admin AFD_REAL_E2E_PASS=xxx \
//	  go test ./engine/ -run TestRealE2E -v
//
// 对一个真实运行的服务端 (本地 build 的 v3.19.78) 走完整链路: 登录 →
// 列目录挑文件 → 多源下载 → 指纹端点拉预期值 → 自动比对 → Verify=ok。
// 验证 stallReader 包裹链 / 限速 / 看门狗 / 指纹闭环对真实 HTTP 栈无回归。

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRealE2E_MultiSourceDownload(t *testing.T) {
	if os.Getenv("AFD_REAL_E2E") == "" {
		t.Skip("需要 AFD_REAL_E2E=1 (双端真实联调)")
	}
	base := os.Getenv("AFD_REAL_E2E_BASE")
	user := os.Getenv("AFD_REAL_E2E_USER")
	pass := os.Getenv("AFD_REAL_E2E_PASS")
	if base == "" || user == "" {
		t.Fatal("需要 AFD_REAL_E2E_BASE / AFD_REAL_E2E_USER / AFD_REAL_E2E_PASS")
	}
	useTempConfig(t)
	useTempDownloadDir(t)
	m, err := NewManager()
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if _, err := m.Login(base, user, pass); err != nil {
		t.Fatalf("Login: %v", err)
	}

	// 两层内挑最小文件 (联调用探针文件放下载根)。
	type item struct {
		rel string
		f   FileEntry
	}
	var pool []item
	var walk func(rel string, depth int)
	walk = func(rel string, depth int) {
		if len(pool) >= 8 || depth > 2 {
			return
		}
		files, _, err := m.cl.listFilesWith(m.currentServer(), rel)
		if err != nil {
			return
		}
		for _, f := range files {
			if f.IsDir {
				walk(rel+"/"+f.Name, depth+1)
				continue
			}
			if f.Size > 0 && f.Size <= 32<<20 {
				pool = append(pool, item{rel: rel + "/" + f.Name, f: f})
			}
		}
	}
	walk("", 0)
	if len(pool) == 0 {
		t.Fatal("下载根两层内没有 32MB 以下文件")
	}
	pick := pool[0]
	for _, it := range pool[1:] {
		if it.f.Size < pick.f.Size {
			pick = it
		}
	}
	pick.rel = pick.rel[1:]
	t.Logf("选中: %s (%d bytes)", pick.rel, pick.f.Size)

	outDir := t.TempDir()
	id, err := m.BuildMultiSourceTask(pick.rel, outDir, 2)
	if err != nil {
		t.Fatalf("BuildMultiSourceTask: %v", err)
	}
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		for _, st := range m.States() {
			if st.ID != id {
				continue
			}
			if st.Status == "done" {
				if st.Size != pick.f.Size {
					t.Fatalf("落盘大小 %d != 服务器 %d", st.Size, pick.f.Size)
				}
				data, rerr := os.ReadFile(filepath.Join(outDir, filepath.Base(pick.rel)))
				if rerr != nil || int64(len(data)) != pick.f.Size {
					t.Fatalf("文件读取/大小不符: %v len=%d", rerr, len(data))
				}
				if st.Verify != "ok" {
					t.Fatalf("指纹比对应 ok (v3.19.78 服务端提供指纹), got %q sha=%s", st.Verify, st.SHA256)
				}
				t.Logf("完成: sha256=%s verify=%s ✓", st.SHA256, st.Verify)
				return
			}
			if st.Status == "error" || (st.Status == "paused" && st.Error != "") {
				t.Fatalf("任务失败: %s", st.Error)
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatal("90s 未完成")
}
