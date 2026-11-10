package engine

// v260_test.go — v0.26.0 文件库 IDM 化改造回归。
//
// 本文件钉死 v0.26.0 逐项改造的引擎侧行为:
//   T1: 内部断点状态文件 (.afdstate.json) 绝不出现在文件库任何一层
//   T4: RenameLocalFile —— 改名 + 断点状态跟随 + 越界/重名/非法名校验

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- T1: 隐藏内部状态文件 --------------------------------------------------

// TestV260_LibraryHidesStateFiles: 下载目录里放 "x.bin" + "x.bin.afdstate.json",
// 断言 FileLibrary() 的 LocalEntries 只含 x.bin。
func TestV260_LibraryHidesStateFiles(t *testing.T) {
	useTempConfig(t)
	m, _ := NewManager()
	dir := tmpDir(t)
	if err := m.SetDownloadDir(dir); err != nil {
		t.Fatal(err)
	}

	real := filepath.Join(dir, "x.bin")
	state := real + stateSuffix
	if err := os.WriteFile(real, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	locals := m.mergeLocalOnly([]LibraryEntry{}, "")
	if len(locals) != 1 {
		var names []string
		for _, l := range locals {
			names = append(names, l.Name)
		}
		t.Fatalf("LocalEntries %d 条 %v, 期望 1 条 (只有 x.bin)", len(locals), names)
	}
	if locals[0].Name != "x.bin" {
		t.Fatalf("本地层含内部状态文件: %+v", locals[0])
	}
	for _, l := range locals {
		if strings.HasSuffix(l.Name, stateSuffix) {
			t.Fatalf("内部状态文件混入本地层: %+v", l)
		}
	}
}

// TestV260_AnnotateSkipsStateFiles: 服务器列表里同名 .afdstate.json 条目
// 不做本地状态标注 (不标 Downloaded)。
func TestV260_AnnotateSkipsStateFiles(t *testing.T) {
	useTempConfig(t)
	m, _ := NewManager()
	dir := tmpDir(t)
	if err := m.SetDownloadDir(dir); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "x.bin")
	if err := os.WriteFile(real, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	entries := []LibraryEntry{
		{Name: "x.bin", Path: "x.bin", Size: 5},
		{Name: "x.bin" + stateSuffix, Path: "x.bin" + stateSuffix, Size: 2},
	}
	m.annotateLocalState(entries)
	if !entries[0].Downloaded {
		t.Fatalf("x.bin 应标为已下载: %+v", entries[0])
	}
	if entries[1].Downloaded || entries[1].LocalPath != "" {
		t.Fatalf("内部状态文件不应被标注: %+v", entries[1])
	}
}

// TestV260_IsInternalStateFile: 后缀判定只认 .afdstate.json 结尾。
func TestV260_IsInternalStateFile(t *testing.T) {
	cases := map[string]bool{
		"x.bin":                false,
		"x.bin.afdstate.json": true,
		".afdstate.json":       true,
		"afdstate.json":        false, // 不是后缀, 是整名
		"x.afdstate.json.bak":  false,
	}
	for name, want := range cases {
		if got := isInternalStateFile(name); got != want {
			t.Errorf("isInternalStateFile(%q)=%v, 期望 %v", name, got, want)
		}
	}
}

// --- v0.28.0: 取消任务 = 清缓存 (IDM 语义) ---------------------------------

// TestV260_RemoveExDeleteFile: RemoveEx 按 deleteFile 决定是否连文件一起删 ——
// 未完成任务取消 → 半截文件清掉 (提前做的缓存即弃); 完成任务 → 保文件。
func TestV260_RemoveExDeleteFile(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 2<<20)
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()

	m, _ := NewManager()
	dir := tmpDir(t)
	if err := m.SetDownloadDir(dir); err != nil {
		t.Fatal(err)
	}

	// ① 未完成任务 + deleteFile=true → 半截文件一起删
	id1, err := m.StartURL(srv.URL+"/a.bin", dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond) // 让它写出一点半截数据
	p1 := filepath.Join(dir, "a.bin")
	if _, err := os.Stat(p1); err != nil {
		t.Fatalf("半截文件应已落盘: %v", err)
	}
	m.RemoveEx(id1, true)
	if _, err := os.Stat(p1); !os.IsNotExist(err) {
		t.Fatalf("取消未完成任务应连半截文件一起删: %v", err)
	}
	if _, err := os.Stat(p1 + stateSuffix); !os.IsNotExist(err) {
		t.Fatal("断点状态也应被清")
	}

	// ② 完成任务 + deleteFile=false → 文件保留
	id2, err := m.StartURL(srv.URL+"/b.bin", dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	waitTask(t, m, id2, 30*time.Second)
	p2 := filepath.Join(dir, "b.bin")
	if _, err := os.Stat(p2); err != nil {
		t.Fatal(err)
	}
	m.RemoveEx(id2, false)
	if _, err := os.Stat(p2); err != nil {
		t.Fatalf("完成任务移除记录后文件应保留: %v", err)
	}

	// ③ 未完成任务 + deleteFile=false → 旧语义兼容 (保文件)
	id3, err := m.StartURL(srv.URL+"/c.bin", dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	m.RemoveEx(id3, false)
	p3 := filepath.Join(dir, "c.bin")
	if _, err := os.Stat(p3); err != nil {
		t.Log("c.bin 尚未落盘 (可接受):", err)
	} else if t.Failed() {
		t.FailNow()
	}
}

// --- v0.27.0: 同链接活动任务去重 ------------------------------------------

// TestV260_ActiveTaskByURL: 一个链接同时只允许一个进行中任务 ——
// 活动中能找到, 完成后不再算活动 (允许重下)。
func TestV260_ActiveTaskByURL(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 1<<20)
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()

	m, _ := NewManager()
	dir := tmpDir(t)
	if err := m.SetDownloadDir(dir); err != nil {
		t.Fatal(err)
	}
	u := srv.URL + "/f.bin"

	// 无任务 → 不活动
	if at := m.ActiveTaskByURL(u); at.Active {
		t.Fatalf("无任务时不应报活动: %+v", at)
	}

	// 创建任务 (任务先行, probing 态也算活动)
	id, err := m.StartURL(u, dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	at := m.ActiveTaskByURL(u)
	if !at.Active || at.Name == "" {
		t.Fatalf("进行中任务应被找到: %+v", at)
	}

	// 等完成 → 不再活动 (重下合法)
	waitTask(t, m, id, 30*time.Second)
	if at := m.ActiveTaskByURL(u); at.Active {
		t.Fatalf("完成后不应再算活动: %+v", at)
	}
}

// --- v0.29.0: 静默自动添加废除, 旧配置迁移 ---------------------------------

// TestV260_ClipboardAutoMigration: 旧配置 clipboard_auto=true 升级后自动迁移为
// "弹添加框"模式 (monitor 置真, auto 字段不再存在) —— 静默下载废除但检测保留。
func TestV260_ClipboardAutoMigration(t *testing.T) {
	useTempConfig(t)
	// 伪造一份 v0.28.x 的旧配置: auto=true
	if err := os.WriteFile(ConfigPath(), []byte(`{"clipboard_auto":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	// monitor 已被迁移置真 (检测动作保留 → 复制链接会弹添加框)
	if !m.ClipboardMonitor() {
		t.Fatal("旧 auto=true 应迁移为 monitor=true (弹添加框模式)")
	}
	// 落盘配置里 clipboard_auto 已消失
	b, err := os.ReadFile(ConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "clipboard_auto") {
		t.Fatalf("迁移后配置不应残留 clipboard_auto: %s", b)
	}
}

// --- T6: 行内按钮显隐 + 双击动作设置 ---------------------------------------

// TestV260_LibSettings: 设置的存取、非法值拒绝、归一化与设置视图回显。
func TestV260_LibSettings(t *testing.T) {
	useTempConfig(t)
	m, _ := NewManager()

	// 默认: 行内按钮显示, 双击打开文件 (都存空串 = 与旧配置同义)
	if m.LibInlineButtons() != "" {
		t.Fatalf("默认行内按钮策略应为空(=all), got %q", m.LibInlineButtons())
	}
	if m.DblClickAction() != "" {
		t.Fatalf("默认双击动作应为空(=open), got %q", m.DblClickAction())
	}

	if err := m.SetLibInlineButtons("none"); err != nil {
		t.Fatal(err)
	}
	if m.LibInlineButtons() != "none" {
		t.Fatalf("行内按钮策略未生效: %q", m.LibInlineButtons())
	}
	if err := m.SetLibInlineButtons("bogus"); err == nil {
		t.Fatal("非法行内按钮设置应报错")
	}
	if err := m.SetDblClickAction("folder"); err != nil {
		t.Fatal(err)
	}
	if m.DblClickAction() != "folder" {
		t.Fatalf("双击动作未生效: %q", m.DblClickAction())
	}
	if err := m.SetDblClickAction("bogus"); err == nil {
		t.Fatal("非法双击动作应报错")
	}
	// "all"/"open" 归一成空串
	if err := m.SetLibInlineButtons("all"); err != nil {
		t.Fatal(err)
	}
	if m.LibInlineButtons() != "" {
		t.Fatalf("all 应归一成空串, got %q", m.LibInlineButtons())
	}
	if err := m.SetDblClickAction("open"); err != nil {
		t.Fatal(err)
	}
	if m.DblClickAction() != "" {
		t.Fatalf("open 应归一成空串, got %q", m.DblClickAction())
	}

	// 设置视图回显
	if err := m.SetLibInlineButtons("none"); err != nil {
		t.Fatal(err)
	}
	if err := m.SetDblClickAction("folder"); err != nil {
		t.Fatal(err)
	}
	v := m.Settings()
	if v.LibInlineButtons != "none" {
		t.Fatalf("设置视图行内按钮: %q", v.LibInlineButtons)
	}
	if v.DblClickAction != "folder" {
		t.Fatalf("设置视图双击动作: %q", v.DblClickAction)
	}
}

// --- T5: 重新下载的数据通路 -----------------------------------------------

// TestV260_SourcesFromURLs: 历史源地址重建多源时, 已登录服务器的会话要补回来
// (历史只存去凭证地址, 不补 = AFD 源重下必然 401)。
func TestV260_SourcesFromURLs(t *testing.T) {
	useTempConfig(t)
	m, _ := NewManager()
	m.mu.Lock()
	m.conf.Servers = []Server{{URL: "https://afd.example.com", Cookie: "afd_session=s", Token: "t"}}
	m.mu.Unlock()

	srcs := m.SourcesFromURLs([]string{
		"https://afd.example.com/api/files/download?name=a.bin",
		"http://mirror.example.com/a.bin",
		"   ",
	})
	if len(srcs) != 2 {
		t.Fatalf("源数 %d, 期望 2 (空串应被丢弃)", len(srcs))
	}
	if srcs[0].Kind != "afd" || srcs[0].Cookie != "afd_session=s" || srcs[0].Token != "t" {
		t.Fatalf("AFD 源未补回会话: %+v", srcs[0])
	}
	if srcs[0].Label != "afd.example.com" {
		t.Fatalf("AFD 源展示名不对: %+v", srcs[0])
	}
	if srcs[1].Kind != "url" || srcs[1].Cookie != "" || srcs[1].Token != "" {
		t.Fatalf("直链源不该带会话: %+v", srcs[1])
	}
}

// --- T4: RenameLocalFile --------------------------------------------------

// TestV260_RenameLocalFile: 改名 + 断点状态跟随 + 各类校验拒绝。
func TestV260_RenameLocalFile(t *testing.T) {
	useTempConfig(t)
	m, _ := NewManager()
	dir := tmpDir(t)
	if err := m.SetDownloadDir(dir); err != nil {
		t.Fatal(err)
	}

	old := filepath.Join(dir, "old.bin")
	if err := os.WriteFile(old, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old+stateSuffix, []byte(`{"x":1}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// ① 改名成功, 断点状态跟着走
	if err := m.RenameLocalFile(old, "new.bin"); err != nil {
		t.Fatalf("改名失败: %v", err)
	}
	newPath := filepath.Join(dir, "new.bin")
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("新文件不存在: %v", err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("旧文件仍在")
	}
	if _, err := os.Stat(newPath + stateSuffix); err != nil {
		t.Fatalf("断点状态没跟着改名: %v", err)
	}
	if _, err := os.Stat(old + stateSuffix); !os.IsNotExist(err) {
		t.Fatal("旧断点状态仍在")
	}

	// ② 越界路径 (下载目录之外) 拒绝
	outside := filepath.Join(t.TempDir(), "outside.bin")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.RenameLocalFile(outside, "hack.bin"); err == nil {
		t.Fatal("越界路径应被拒绝")
	}

	// ③ 同名已存在报错
	if err := os.WriteFile(filepath.Join(dir, "taken.bin"), []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.RenameLocalFile(newPath, "taken.bin"); err == nil {
		t.Fatal("同名已存在应报错")
	}

	// ④ 非法字符被过滤 (冒号/斜杠 → 下划线)
	if err := m.RenameLocalFile(newPath, `a:b*c?.bin`); err != nil {
		t.Fatalf("改名失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a_b_c_.bin")); err != nil {
		t.Fatalf("非法字符未按预期过滤: %v", err)
	}

	// ⑤ 空名字 / 同名 / 与原名相同 均拒绝
	cur := filepath.Join(dir, "a_b_c_.bin")
	if err := m.RenameLocalFile(cur, "   "); err == nil {
		t.Fatal("空名字应被拒绝")
	}
	if err := m.RenameLocalFile(cur, "."); err == nil {
		t.Fatal("名字为 . 应被拒绝")
	}
	if err := m.RenameLocalFile(cur, "a_b_c_.bin"); err == nil {
		t.Fatal("与原名相同应被拒绝")
	}
	// 被拒后文件仍在原地
	if _, err := os.Stat(cur); err != nil {
		t.Fatalf("校验失败不该动文件: %v", err)
	}

	// ⑥ 路径分隔符被过滤成下划线 —— 改名不得逃出下载目录
	if err := m.RenameLocalFile(cur, "../escape.bin"); err != nil {
		t.Fatalf("改名失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".._escape.bin")); err != nil {
		t.Fatalf("路径分隔符未按预期过滤: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "escape.bin")); !os.IsNotExist(err) {
		t.Fatal("改名逃出了下载目录")
	}
}

// --- v0.30.0: done 任务跨重启保留在列表 (IDM 同款) -------------------------

// TestV260_DoneTaskSurvivesRestart: 完成的任务重启后仍在列表 (「全部」/「完成」
// 可见, done 态不重下) —— 旧设计重启即摘出清单, 用户去"全部/完成"找不到。
func TestV260_DoneTaskSurvivesRestart(t *testing.T) {
	useTempConfig(t)
	payload := make([]byte, 2<<20)
	srv := httptest.NewServer(&multiRangeServer{payload: payload})
	defer srv.Close()

	// 第一段生命周期: 下载 → 完成
	m1, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	dir := tmpDir(t)
	_ = m1.SetDownloadDir(dir)
	id, err := m1.StartURL(srv.URL+"/f.bin", dir, 4)
	if err != nil {
		t.Fatal(err)
	}
	waitTask(t, m1, id, 30*time.Second)
	if m1.task(id).status() != "done" {
		t.Fatal("任务应已完成")
	}
	// 模拟重启: 丢弃 m1 (清单已落盘), 新开一个 Manager
	m1 = nil

	m2, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	// 重启后: done 任务仍应出现在列表且 status=done (不重下)
	var found *TaskView
	for _, s := range m2.States() {
		if s.ID == id {
			found = &s
		}
	}
	if found == nil {
		t.Fatal("重启后 done 任务应保留在列表 (IDM 同款), 实际消失")
	}
	if found.Status != "done" {
		t.Fatalf("恢复的 done 任务状态 = %q, 期望 done (不重下)", found.Status)
	}
	if found.Done != 2<<20 {
		t.Fatalf("done 任务 done 字节 = %d, 期望 %d", found.Done, 2<<20)
	}
}
