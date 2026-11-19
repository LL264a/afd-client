package main

// cli_test.go — v0.36.3 命令行接口回归 (解析/IPC 协议)。

import (
	"reflect"
	"testing"
)

func mustReq(t *testing.T, args []string) *CLIRequest {
	t.Helper()
	req := parseCliArgs(args)
	if req == nil {
		t.Fatalf("parseCliArgs(%v) = nil, 期望请求", args)
	}
	return req
}

func TestCli_Basic(t *testing.T) {
	req := mustReq(t, []string{"/d", "http://x/f.bin"})
	if len(req.URLs) != 1 || req.URLs[0] != "http://x/f.bin" {
		t.Fatalf("urls = %v", req.URLs)
	}
	if req.Silent {
		t.Fatal("默认非静默 (IDM 同款: 不带 /a 弹对话框)")
	}
}

func TestCli_InlineAndDashForms(t *testing.T) {
	cases := []struct {
		args []string
		url  string
	}{
		{[]string{"/d=http://x/a.bin"}, "http://x/a.bin"},
		{[]string{"-d", "http://x/b.bin"}, "http://x/b.bin"},
		{[]string{"/D", "http://x/c.bin"}, "http://x/c.bin"}, // 大小写不敏感
		{[]string{"/url", "http://x/d.bin"}, "http://x/d.bin"},
	}
	for _, tc := range cases {
		req := mustReq(t, tc.args)
		if len(req.URLs) != 1 || req.URLs[0] != tc.url {
			t.Errorf("%v → %v, 期望 [%s]", tc.args, req.URLs, tc.url)
		}
	}
}

func TestCli_DirAndName(t *testing.T) {
	req := mustReq(t, []string{"/d", "http://x/f.bin", "/p", `D:\Download`, "/f", "out.bin"})
	if req.Dir != `D:\Download` || req.Name != "out.bin" {
		t.Fatalf("dir=%q name=%q", req.Dir, req.Name)
	}
	// 内联形式
	req = mustReq(t, []string{"/d=http://x/f.bin", "/p=D:\\DL"})
	if req.Dir != `D:\DL` {
		t.Fatalf("内联 /p = %q", req.Dir)
	}
	// /f 仅对单链接生效
	req = mustReq(t, []string{"/d", "u1", "/d", "u2", "/f", "x.bin"})
	if len(req.URLs) != 2 || req.Name != "" {
		t.Fatalf("多链接应清掉 /f: urls=%v name=%q", req.URLs, req.Name)
	}
}

func TestCli_Silent(t *testing.T) {
	for _, flag := range []string{"/a", "-n", "/silent"} {
		req := mustReq(t, []string{flag, "/d", "u1"})
		if !req.Silent {
			t.Fatalf("%s 应置静默", flag)
		}
	}
}

func TestCli_UrlWithEquals(t *testing.T) {
	// URL 自带 "=" → 不得被拆成 flag=value
	req := mustReq(t, []string{"/d", "https://x/file?size=1&n=2"})
	if req.URLs[0] != "https://x/file?size=1&n=2" {
		t.Fatalf("url 被破坏: %q", req.URLs[0])
	}
	// /d 后紧跟另一个参数 → 不吞值
	req = parseCliArgs([]string{"/d", "/a"})
	if req != nil {
		t.Fatalf("/d 后无值应返回 nil, got %+v", req)
	}
}

func TestCli_NoRequest(t *testing.T) {
	for _, args := range [][]string{
		{}, {"/s"}, {"-x", "y"}, {"http://x/f.bin"}, // 裸 URL 不带 /d → 非请求
		{"/d"}, // /d 无值
	} {
		if req := parseCliArgs(args); req != nil {
			t.Errorf("parseCliArgs(%v) 应为 nil, got %+v", args, req)
		}
	}
}

func TestCli_IpcRoundtrip(t *testing.T) {
	if cliIpcMessage(nil) != "show" {
		t.Fatal("nil 请求应发 show (旧协议兼容)")
	}
	req := &CLIRequest{URLs: []string{"http://x/f.bin"}, Dir: `D:\DL`, Name: "out.bin", Silent: true}
	line := cliIpcMessage(req)
	back := parseCliIpcMessage(line)
	if back == nil || !reflect.DeepEqual(req, back) {
		t.Fatalf("IPC 往返不一致: %q → %+v", line, back)
	}
	// 旧行为与非 add 行
	if parseCliIpcMessage("show") != nil {
		t.Fatal("show 行不应解析为请求")
	}
	if parseCliIpcMessage("add\tnot-json") != nil {
		t.Fatal("坏 JSON 应返回 nil")
	}
}

// TestCli_PendingQueue: 前端未就绪时 IPC 请求入队, ready 后冲账 (A 刚启动
// B 立刻转发的竞态); 就绪后请求直通。
func TestCli_PendingQueue(t *testing.T) {
	cliPendingMu.Lock()
	cliPending = nil
	cliReadyStore = false
	cliStartupReq = nil
	cliPendingMu.Unlock()
	t.Cleanup(func() {
		cliPendingMu.Lock()
		cliPending = nil
		cliReadyStore = false
		cliStartupReq = nil
		cliPendingMu.Unlock()
	})

	var got []CLIRequest
	emit := func(r CLIRequest) { got = append(got, r) }

	cliDeliver(CLIRequest{URLs: []string{"u1"}}, emit)
	if len(got) != 0 {
		t.Fatalf("未就绪不应 emit, got %v", got)
	}
	cliMarkReady(emit)
	if len(got) != 1 || got[0].URLs[0] != "u1" {
		t.Fatalf("ready 应冲账积压请求, got %v", got)
	}
	cliDeliver(CLIRequest{URLs: []string{"u2"}}, emit)
	if len(got) != 2 || got[1].URLs[0] != "u2" {
		t.Fatalf("就绪后应直通, got %v", got)
	}
	// ready 只冲账一次 (cliMarkReady 幂等性: 再次调用不重复发 u1)
	cliMarkReady(emit)
	if len(got) != 2 {
		t.Fatalf("重复 ready 不应重复下发, got %v", got)
	}
}
