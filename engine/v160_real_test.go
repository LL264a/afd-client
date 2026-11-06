package engine

// v160_real_test.go — 真实服务端端到端验证 (环境变量门控, 默认跳过)。
//
//	AFD_REAL_E2E=1 go test ./engine/ -run TestRealE2E -v
//
// 两种模式:
//   - 设 AFD_REAL_E2E_BASE/USER/PASS → 登录模式 (对本地 build 的 v3.19.78
//     服务端联调, 含指纹端点, 默认断言 verify=ok)
//   - 不设 → 真实配置模式 (读 %USERPROFILE%\.afd-client.json 的会话打
//     生产面板; v3.19.77 无指纹端点 → 下载完好但无比对)
//
// 指纹断言可用 AFD_REAL_E2E_WANT_VERIFY 覆盖 (ok | 其他值 = 精确断言;
// 未设时登录模式期望 ok, 真实配置模式只打印不断言)。

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRealE2E_MultiSourceDownload(t *testing.T) {
	if os.Getenv("AFD_REAL_E2E") == "" {
		t.Skip("需要 AFD_REAL_E2E=1 (真实服务端端到端)")
	}
	base := os.Getenv("AFD_REAL_E2E_BASE")
	wantVerify, wantSet := os.LookupEnv("AFD_REAL_E2E_WANT_VERIFY")
	if base == "" {
		// 真实配置模式: 读真实 ~/.afd-client.json (不能用 useTempConfig,
		// 那会指到空配置); 下载目录仍隔离, 任务落 t.TempDir()。
		useTempDownloadDir(t)
	} else {
		useTempConfig(t)
		useTempDownloadDir(t)
	}
	m, err := NewManager()
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if base != "" {
		user := os.Getenv("AFD_REAL_E2E_USER")
		pass := os.Getenv("AFD_REAL_E2E_PASS")
		if user == "" {
			t.Fatal("登录模式需要 AFD_REAL_E2E_USER / AFD_REAL_E2E_PASS")
		}
		if _, err := m.Login(base, user, pass); err != nil {
			t.Fatalf("Login: %v", err)
		}
		if !wantSet {
			wantVerify = "ok" // v3.19.78+ 服务端应提供指纹
		}
	} else if m.Session().Mode != "cluster" {
		t.Fatalf("真实配置无有效会话: mode=%q", m.Session().Mode)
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
				if wantSet {
					if st.Verify != wantVerify {
						t.Fatalf("指纹比对 = %q, 期望 %q (sha=%s)", st.Verify, wantVerify, st.SHA256)
					}
				}
				t.Logf("完成: sha256=%s verify=%q", st.SHA256, st.Verify)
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
