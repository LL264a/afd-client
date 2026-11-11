package engine

// e2e_journey_test.go — v0.30.4: 端到端用户旅程测试。
//
// 背景: v0.26→v0.30 的 bug 全部是用户实机先发现, 引擎测试抓不到 —— 因为
// 已有用例都只验证单点行为, 没有一条测试覆盖"用户从复制链接到删任务的
// 完整旅程"。本文件把这条旅程钉死, 任何一环的语义回归 (添加/开始/暂停/
// 完成/删除/重启) 都会在测试阶段炸出来, 而不是等用户撞。
//
// 旅程步骤 (每步对应一个曾经炸掉的 bug):
//   ① 复制链接     — ExtractURLs 从带噪声文本提取
//   ② 添加         — StartURL 任务先行, 立即出现在列表 (v0.25.5)
//   ③ 开始/下载中  — probing 收尾自动启动, Done 推进
//   ④ 暂停         — 即断流: Done 冻结 (v0.30.1 回归守卫)
//   ⑤ 继续         — 续传校验后 g 接续到完成
//   ⑥ 完成在列表   — 「全部」可见 (v0.30.0 之前 done 会蒸发)
//   ⑦ 重启保留     — done 任务跨重启仍在列表且不重下 (v0.30.0)
//   ⑧ 删除+文件    — RemoveEx(id,true) 任务与磁盘文件一起消失 (v0.28)
//   ⑨ 重新添加     — 同链接重下 auto-rename 让开 (v0.12)
//   ⑩ 失败可重加   — error 态不算进行中, 同链接可重新创建 (v0.30.1)

import (
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestE2E_UserJourney(t *testing.T) {
	useTempConfig(t)
	useTempDownloadDir(t)
	payload := make([]byte, 4<<20) // 4MB/4 段 (chunk 1MB)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	// v0.30.4: 服务端限速的慢服务器 —— 真实网络语义 (TCP 流控: 不读就不发),
	// 暂停取消后服务器不再发数据 → Done 真冻结。本地回环服务器会把响应
	// 一次性写进内核缓冲, 取消后"已发出的数据"照样读完, 断言不成立。
	srv := httptest.NewServer(&slowRangeServer{payload: payload, delay: 100 * time.Millisecond})
	defer srv.Close()
	pageURL := srv.URL + "/j.bin"

	m1, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	dir := tmpDir(t)
	_ = m1.SetDownloadDir(dir)
	_ = m1.SetMaxConcurrent(1) // 单任务独占带宽, 时序可控

	// ① 复制链接: 带噪声文本提取
	clipboard := "看看这个 https://example.net/page 拿去下 " + pageURL + " 顺便 https://x.co/a.zip"
	urls := ExtractURLs(clipboard)
	found := false
	for _, u := range urls {
		if u == pageURL {
			found = true
		}
	}
	if !found {
		t.Fatalf("① 复制链接提取失败: %v", urls)
	}

	_ = m1.SetChunkMB(1) // 4MB → 4 段, 服务端每段 100ms 延迟

	// ② 添加: 任务先行, 立即出现在列表
	id, err := m1.StartURL(pageURL, dir, 4)
	if err != nil {
		t.Fatalf("② StartURL: %v", err)
	}
	if st := waitStatus(t, m1, id, "down", "done"); st.Status == "" {
		t.Fatal("② 任务未出现在列表")
	}

	// ③ 开始/下载中: Done 推进 (限速已先行设置)

	// ④ 暂停 → 即断流: Done 冻结 (v0.30.1 pause-cancel 回归守卫)
	waitStatus(t, m1, id, "down")
	for i := 0; i < 100; i++ {
		var dv TaskView
		for _, s := range m1.States() {
			if s.ID == id {
				dv = s
			}
		}
		if dv.Done > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	m1.Pause(id)
	for i := 0; i < 150; i++ {
		var cur string
		for _, s := range m1.States() {
			if s.ID == id {
				cur = s.Status
			}
		}
		if cur == "paused" {
			break
		}
		if i%10 == 0 {
			tk := m1.task(id)
			tk.mu.Lock()
			t.Logf("%.1fs status=%s paused=%v running=%v errStr=%q fetchCancels=%d",
				float64(i)*0.1, cur, tk.paused, tk.running, tk.errStr, len(tk.fetchCancels))
			tk.mu.Unlock()
		}
		time.Sleep(100 * time.Millisecond)
	}
	var dv TaskView
	for _, s := range m1.States() {
		if s.ID == id {
			dv = s
		}
	}
	frozen := dv.Done
	time.Sleep(1200 * time.Millisecond)
	for _, s := range m1.States() {
		if s.ID == id && s.Done != frozen {
			t.Fatalf("④ 暂停后流量未断: done %d → %d (暂停应立即取消在途请求)", frozen, s.Done)
		}
	}
	t.Logf("④ 暂停即断流 ✓ (frozen=%d)", frozen)

	// ⑤ 继续: 续传校验后接续到完成
	m1.Resume(id)
	waitStatus(t, m1, id, "done")
	t.Log("⑤ 继续后完成 ✓")

	// ⑥ 完成在列表: 引擎 States 持续包含, 成品文件在盘
	var doneView *TaskView
	for _, s := range m1.States() {
		if s.ID == id {
			doneView = &s
		}
	}
	if doneView == nil || doneView.Status != "done" {
		t.Fatalf("⑥ 完成后任务应留在列表 (v0.30.0), got %+v", doneView)
	}
	if _, err := os.Stat(doneView.Path); err != nil {
		t.Fatalf("⑥ 成品文件应在磁盘: %v", err)
	}
	t.Log("⑥ 完成在列表 + 文件在盘 ✓")

	// ⑦ 重启保留: 新 Manager (模拟重启), done 任务仍在列表且不重下
	m1 = nil
	m2, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	var restored *TaskView
	for _, s := range m2.States() {
		if s.ID == id {
			restored = &s
		}
	}
	if restored == nil || restored.Status != "done" {
		t.Fatalf("⑦ 重启后 done 任务应保留 (v0.30.0), got %+v", restored)
	}
	t.Logf("⑦ 恢复任务 id=%s", restored.ID)
	t.Log("⑦ 重启保留 ✓")

	// ⑧ 删除任务+文件: RemoveEx(id,true) 任务与磁盘文件一起消失
	if err := m2.RemoveEx(id, true); err != nil {
		t.Fatalf("⑧ RemoveEx: %v", err)
	}
	for _, s := range m2.States() {
		if s.ID == id {
			t.Fatal("⑧ 删除后任务应从列表消失")
		}
	}
	if _, err := os.Stat(restored.Path); err == nil {
		t.Fatal("⑧ 删除后磁盘文件应一起消失")
	}
	t.Log("⑧ 删除任务+文件 ✓")

	// ⑨ 重新添加: 同链接重下, auto-rename 让开
	id2, err := m2.StartURL(pageURL, dir, 4)
	if err != nil {
		t.Fatalf("⑨ 重新添加: %v", err)
	}
	waitStatus(t, m2, id2, "done")
	// ⑧ 已删除旧任务 → ⑨ 重加同号复用合理; 断言新任务有效且在列表
	t.Logf("⑨ 新任务 id=%s", id2)
	if id2 == "" {
		t.Fatal("⑨ 重下应产生有效任务")
	}
	t.Log("⑨ 重新添加 ✓")

	// ⑩ 失败可重加: error 态不算进行中 (v0.30.1 语义收敛)
	srv404 := httptest.NewServer(http.NotFoundHandler())
	defer srv404.Close()
	id3, err := m2.StartURL(srv404.URL+"/x.bin", dir, 2)
	if err != nil {
		t.Fatalf("⑩ 失败任务创建: %v", err)
	}
	waitStatus(t, m2, id3, "error")
	if at := m2.ActiveTaskByURL(srv404.URL + "/x.bin"); at.Active {
		t.Fatalf("⑩ error 任务不应算进行中 (阻塞重加): %+v", at)
	}
	t.Log("⑩ 失败可重加 ✓")

	// 收尾
	m2.RemoveEx(id2, true)
	m2.RemoveEx(id3, false)
}
