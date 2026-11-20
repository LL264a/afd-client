package engine

// v060_test.go — v0.6.0 回归测试: 把这轮修掉的缺陷逐条钉住。
//
//  1. 服务器忽略 Range → 不能写坏文件 (降级单流)
//  2. 服务器给的 Content-Range 起点不对 → 必须拒绝, 不能落盘
//  3. 断点续传: 清单记源 → 重启后恢复的任务能继续下完
//  4. 下载目录真正生效 (之前回落到进程 CWD)
//  5. Disconnect 按地址 → 断对机器
//  6. 文件库支持子目录
//  7. /api/files 大目录信封形态兼容
//  8. 同时下载任务数上限 → 第二个任务排队

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// --- 1. 不支持 Range 的服务器 ------------------------------------------------

// noRangeServer: 无视 Range, 一律回整份 200。
type noRangeServer struct {
	payload []byte
	hits    atomic.Int64
}

func (s *noRangeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Length", strconv.Itoa(len(s.payload)))
	if r.Method == http.MethodHead {
		return
	}
	s.hits.Add(1)
	_, _ = w.Write(s.payload)
}

func TestV060_NoRangeServer_DoesNotCorruptFile(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 3<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&noRangeServer{payload: payload})
	defer srv.Close()

	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	outDir := tmpDir(t)
	id, err := m.StartURL(srv.URL+"/plain.bin", outDir, 4)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	st := waitTask(t, m, id, 30*time.Second)
	if st.Status != "done" {
		t.Fatalf("状态 = %q err=%q, 期望 done", st.Status, st.Error)
	}
	if st.Done != int64(len(payload)) {
		t.Fatalf("已下载 %d, 期望 %d", st.Done, len(payload))
	}
	got, err := os.ReadFile(filepath.Join(outDir, "plain.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(got) != sha256.Sum256(payload) {
		t.Fatal("不支持 Range 的服务器下, 落盘内容与源不一致 (文件被写坏)")
	}
}

// --- 2. Content-Range 起点不符 ----------------------------------------------

// badRangeServer: 回 206, 但 Content-Range 的起点是错的。
type badRangeServer struct{}

func (s *badRangeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	total := 4 << 20
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.Itoa(total))
		return
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes 100-%d/%d", total-1, total))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(make([]byte, 1024))
}

func TestV060_WrongContentRange_IsRejected(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	srv := httptest.NewServer(&badRangeServer{})
	defer srv.Close()

	m, _ := NewManager()
	outDir := tmpDir(t)
	id, err := m.StartURL(srv.URL+"/bad.bin", outDir, 2)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	st := waitTask(t, m, id, 30*time.Second)
	if st.Status != "error" {
		t.Fatalf("状态 = %q, 期望 error (Content-Range 起点不符必须拒绝)", st.Status)
	}
	if !strings.Contains(st.Error, "Content-Range") {
		t.Fatalf("错误信息 = %q, 期望提到 Content-Range", st.Error)
	}
}

// --- 3. 断点续传: 重启后能继续 ----------------------------------------------

// slowRangeServer: 支持 Range, 但每个请求先睡一会儿 (便于在中途重启)。
type slowRangeServer struct {
	payload []byte
	delay   time.Duration
}

func (s *slowRangeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.delay > 0 {
		time.Sleep(s.delay)
	}
	total := int64(len(s.payload))
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
		return
	}
	start, end := int64(0), total-1
	if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
		parts := strings.SplitN(strings.TrimPrefix(rng, "bytes="), "-", 2)
		if v, err := strconv.ParseInt(parts[0], 10, 64); err == nil {
			start = v
		}
		if len(parts) == 2 && parts[1] != "" {
			if v, err := strconv.ParseInt(parts[1], 10, 64); err == nil {
				end = v
			}
		}
		if end >= total {
			end = total - 1
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(s.payload[start : end+1])
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
	_, _ = w.Write(s.payload)
}

func TestV060_RestoredTask_CanResume(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 24<<20) // 24MB → 2MB 分段 = 12 段, 够慢
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&slowRangeServer{payload: payload, delay: 120 * time.Millisecond})
	defer srv.Close()

	outDir := tmpDir(t)
	m1, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := m1.SetChunkMB(2); err != nil { // 2MB 分段 → 12 段
		t.Fatal(err)
	}
	id, err := m1.StartURL(srv.URL+"/resume.bin", outDir, 2)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	// 等到有进度再中断 (必须是在下途中, 不是已下完)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, tv := range m1.States() {
			if tv.ID == id && tv.Done > 0 && tv.Status == "down" {
				goto interrupted
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
interrupted:
	m1.Pause(id)
	time.Sleep(400 * time.Millisecond) // 等 worker 退出
	partial := 0
	for _, tv := range m1.States() {
		if tv.ID == id {
			partial = int(tv.Done)
		}
	}
	if partial == 0 {
		t.Fatal("中断前没有下载到任何字节, 测试无意义")
	}
	if partial >= len(payload) {
		t.Fatal("中断前已下完, 测不到续传")
	}

	// 模拟重启: 同一个配置目录 → 清单会被读回来
	m2, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	restored := findTask(m2.States(), id)
	if restored == nil {
		mb, _ := os.ReadFile(m2.manifestPath)
		sb, _ := os.ReadFile(filepath.Join(outDir, "resume.bin.afdstate.json"))
		ents, _ := os.ReadDir(outDir)
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Fatalf("重启后应恢复出该任务\nmanifest=%s\nstate=%s\noutDir=%v\nm2order=%v", string(mb), string(sb), names, m2.order)
	}
	if restored.Status != "paused" {
		t.Fatalf("恢复出的任务状态 = %q, 期望 paused (不能自动开跑)", restored.Status)
	}
	if len(restored.Sources) == 0 {
		t.Fatal("恢复出的任务没有源 —— 清单必须记源, 否则续传无从下手")
	}
	// 状态文件可能比实时进度少一个分段 (分段标记完成 → 落盘之间的固有窗口),
	// 但不能少更多 (那说明落盘的是旧快照)。
	chunkSize := int64(1 << 20)
	if dv := m2.TaskDetail(id); len(dv.Chunks) > 0 { // v0.35.0: 段表经 TaskDetail 取 (States 已拆出)
		chunkSize = dv.Chunks[0].End - dv.Chunks[0].Start + 1
	}
	if restored.Done <= 0 || restored.Done > int64(partial) {
		t.Fatalf("恢复出的进度 = %d, 期望在 (0, %d] 之间", restored.Done, partial)
	}
	if int64(partial)-restored.Done > chunkSize {
		t.Fatalf("恢复出的进度落后 %d 字节 (> 一个分段 %d) —— 落盘的是旧快照",
			int64(partial)-restored.Done, chunkSize)
	}
	// 继续 → 应能下完
	m2.Resume(id)
	st := waitTask(t, m2, id, 60*time.Second)
	if st.Status != "done" {
		t.Fatalf("续传后状态 = %q err=%q, 期望 done", st.Status, st.Error)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "resume.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(got) != sha256.Sum256(payload) {
		t.Fatal("续传后落盘内容与源不一致")
	}
}

// --- 4. 下载目录生效 --------------------------------------------------------

func TestV060_DownloadDir_Applied(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 1<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&noRangeServer{payload: payload})
	defer srv.Close()

	m, _ := NewManager()
	dir := tmpDir(t)
	if err := m.SetDownloadDir(dir); err != nil {
		t.Fatal(err)
	}
	if got := m.DownloadDir(); got != dir {
		t.Fatalf("DownloadDir = %q, 期望 %q", got, dir)
	}
	// outDir 传空 → 应落到设置的目录 (v0.5.0 落到进程 CWD)
	if _, err := m.StartURL(srv.URL+"/dir.bin", "", 2); err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(dir, "dir.bin")); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("文件没有落到设置的下载目录")
}

// --- 5. Disconnect 按地址 ---------------------------------------------------

func TestV060_Disconnect_ByURL(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	mk := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/web-auth/login":
				http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "sess-" + name})
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "token": "tok-" + name})
			default:
				_ = json.NewEncoder(w).Encode([]map[string]any{})
			}
		}))
	}
	s1 := mk("one")
	defer s1.Close()
	s2 := mk("two")
	defer s2.Close()

	m, _ := NewManager()
	if _, err := m.Login(s1.URL, "u", "p"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Login(s2.URL, "u", "p"); err != nil {
		t.Fatal(err)
	}
	if n := len(m.Session().Servers); n != 2 {
		t.Fatalf("应有 2 台服务器, got %d", n)
	}
	m.Disconnect(s1.URL)
	servers := m.Session().Servers
	if len(servers) != 1 {
		t.Fatalf("断开后应剩 1 台, got %d", len(servers))
	}
	if servers[0].URL != s2.URL {
		t.Fatalf("断错了机器: 剩下的是 %q, 期望 %q", servers[0].URL, s2.URL)
	}
}

// --- 6/7. 文件库子目录 + 信封形态 -------------------------------------------

// fakePanel2: 可控的假面板 (子目录 + 信封形态)。
func fakePanel2(t *testing.T, files map[string][]map[string]any, envelope bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/web-auth/login":
			http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "sess-x"})
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "token": "tok-x"})
		case "/api/files":
			dir := r.URL.Query().Get("path")
			list := files[dir]
			if list == nil {
				list = []map[string]any{}
			}
			if envelope {
				_ = json.NewEncoder(w).Encode(map[string]any{"entries": list, "truncated": true, "total": len(list)})
				return
			}
			_ = json.NewEncoder(w).Encode(list)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return srv
}

func TestV060_FileLibrary_Subdirectory(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	files := map[string][]map[string]any{
		"": {
			{"name": "movie.mp4", "size": 100, "is_dir": false, "mod_time": "11-02 10:00"},
			{"name": "sub", "size": 0, "is_dir": true, "mod_time": "11-02 10:00"},
		},
		"sub": {
			{"name": "inner.iso", "size": 200, "is_dir": false, "mod_time": "11-02 10:00"},
		},
	}
	srv := fakePanel2(t, files, false)
	defer srv.Close()

	m, _ := NewManager()
	if _, err := m.Login(srv.URL, "u", "p"); err != nil {
		t.Fatal(err)
	}
	lib, err := m.FileLibrary("")
	if err != nil {
		t.Fatal(err)
	}
	if len(lib.Entries) != 2 {
		t.Fatalf("下载根应有 2 项, got %d", len(lib.Entries))
	}
	if !lib.Entries[0].IsDir || lib.Entries[0].Name != "sub" {
		t.Fatalf("目录应排在前面, got %+v", lib.Entries[0])
	}
	sub, err := m.FileLibrary("sub")
	if err != nil {
		t.Fatal(err)
	}
	if len(sub.Entries) != 1 || sub.Entries[0].Name != "inner.iso" || sub.Entries[0].Path != "sub/inner.iso" {
		t.Fatalf("子目录列表不对: %+v", sub.Entries)
	}
}

func TestV060_FileLibrary_EnvelopeShape(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	files := map[string][]map[string]any{
		"": {{"name": "a.bin", "size": 1, "is_dir": false, "mod_time": "11-02 10:00"}},
	}
	srv := fakePanel2(t, files, true) // 信封形态 (超大目录截断)
	defer srv.Close()

	m, _ := NewManager()
	if _, err := m.Login(srv.URL, "u", "p"); err != nil {
		t.Fatal(err)
	}
	lib, err := m.FileLibrary("")
	if err != nil {
		t.Fatalf("信封形态应能解析: %v", err)
	}
	if len(lib.Entries) != 1 || lib.Entries[0].Name != "a.bin" {
		t.Fatalf("信封解析结果不对: %+v", lib.Entries)
	}
	if !lib.Truncated {
		t.Fatal("截断标记应透出给 UI")
	}
}

// --- 8. 同时下载任务数上限 --------------------------------------------------

func TestV060_MaxConcurrent_QueuesExtraTask(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 4<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&slowRangeServer{payload: payload, delay: 400 * time.Millisecond})
	defer srv.Close()

	m, _ := NewManager()
	if err := m.SetChunkMB(1); err != nil { // 4 段
		t.Fatal(err)
	}
	if err := m.SetMaxConcurrent(1); err != nil {
		t.Fatal(err)
	}
	outDir := tmpDir(t)
	id1, err := m.StartURL(srv.URL+"/one.bin", outDir, 1)
	if err != nil {
		t.Fatal(err)
	}
	// v0.37.0: 等第一个任务真正开跑 (down) 再起第二个 —— 旧版两个任务
	// 并发探测, 谁先探测完谁先抢到槽位, 第二个任务未必是"排队的那个"
	// (race 模式下顺序会翻转 → 第二个直接开跑, 观测不到 queued → 偶发红)。
	// 先等 task1 down, 则 task2 必然排队 (槽位已被占)。
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if tv := findTask(m.States(), id1); tv != nil && tv.Status == "down" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if tv := findTask(m.States(), id1); tv == nil || tv.Status != "down" {
		t.Fatalf("第一个任务应进入下载中, got %+v", tv)
	}
	id2, err := m.StartURL(srv.URL+"/two.bin", outDir, 1)
	if err != nil {
		t.Fatal(err)
	}
	// 第二个任务应排队
	deadline = time.Now().Add(5 * time.Second)
	sawQueued := false
	for time.Now().Before(deadline) {
		tv := findTask(m.States(), id2)
		if tv != nil && tv.Status == "queued" {
			sawQueued = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !sawQueued {
		tv := findTask(m.States(), id2)
		got := "?"
		if tv != nil {
			got = tv.Status
		}
		t.Fatalf("第二个任务状态 = %q, 期望 queued (同时下载任务数上限=1)", got)
	}
	// 第一个跑完后, 第二个应自动接上
	st := waitTask(t, m, id2, 60*time.Second)
	if st.Status != "done" {
		t.Fatalf("排队任务最终状态 = %q err=%q, 期望 done", st.Status, st.Error)
	}
}

// --- 辅助 -------------------------------------------------------------------

func waitTask(t *testing.T, m *Manager, id string, timeout time.Duration) TaskView {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var st TaskView
	for time.Now().Before(deadline) {
		if tv := findTask(m.States(), id); tv != nil {
			st = *tv
			if st.Status == "done" || st.Status == "error" {
				// v0.25.4: done 需等完成收尾 (finisher 单点) 跑完,
				// 否则断言哈希/断点清理的用例会和收尾赛跑。
				if st.Status == "done" {
					if tk := m.task(id); tk == nil || !tk.finished.Load() {
						continue
					}
				}
				return st
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return st
}

func findTask(list []TaskView, id string) *TaskView {
	for i := range list {
		if list[i].ID == id {
			return &list[i]
		}
	}
	return nil
}
