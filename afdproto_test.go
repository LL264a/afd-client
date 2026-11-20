package main

// afdproto_test.go — afd:// URL 协议回归 (v0.36.4)。
//
// 覆盖: 正常解析 / 编码参数 / 非 afd 前缀 / 缺 url / silent 参数被忽略
// (安全铁律) / scheme 白名单 / cli.go parseCliArgs 的协议接入。

import (
	"testing"
)

func TestAfdURL_Basic(t *testing.T) {
	req := parseAfdURL("afd://download?url=https%3A%2F%2Fx%2Ff.bin")
	if req == nil {
		t.Fatal("正常链接应解析成功")
	}
	if len(req.URLs) != 1 || req.URLs[0] != "https://x/f.bin" {
		t.Fatalf("urls = %v", req.URLs)
	}
	if req.Silent {
		t.Fatal("安全铁律: afd:// 链接永远非静默 (网页可构造触发)")
	}
	if req.Dir != "" || req.Name != "" {
		t.Fatalf("未带的 name/dir 参数应留空: %+v", req)
	}
}

func TestAfdURL_EncodedParams(t *testing.T) {
	// name/dir 是 urlencoded 的中文与 Windows 路径
	req := parseAfdURL("afd://download?url=https%3A%2F%2Fx%2Ff.bin" +
		"&name=%E7%94%B5%E5%BD%B1.mkv&dir=D%3A%5C%E4%B8%8B%E8%BD%BD")
	if req == nil || len(req.URLs) != 1 || req.URLs[0] != "https://x/f.bin" {
		t.Fatalf("req = %+v", req)
	}
	if req.Name != "电影.mkv" {
		t.Fatalf("name = %q", req.Name)
	}
	if req.Dir != `D:\下载` {
		t.Fatalf("dir = %q", req.Dir)
	}
	if req.Silent {
		t.Fatal("带 name/dir 也必须非静默")
	}
	// 大小写不敏感: 协议头 + action 词 + 参数名
	if r := parseAfdURL("AFD://DOWNLOAD?URL=ftp%3A%2F%2Fy%2Fg.zip"); r == nil || len(r.URLs) != 1 || r.URLs[0] != "ftp://y/g.zip" {
		t.Fatalf("大小写不敏感解析失败: %+v", r)
	}
	// 引号包裹 (协议唤起可能连引号一起传进来)
	if r := parseAfdURL(`"afd://download?url=https%3A%2F%2Fx%2Ff.bin"`); r == nil || r.URLs[0] != "https://x/f.bin" {
		t.Fatalf("带引号应可解析: %+v", r)
	}
	// 首尾空白容忍
	if r := parseAfdURL("  afd://download?url=https%3A%2F%2Fx%2Ff.bin  "); r == nil {
		t.Fatal("首尾空白应可解析")
	}
	// afd://download/ 尾斜杠形式
	if r := parseAfdURL("afd://download/?url=https%3A%2F%2Fx%2Ff.bin"); r == nil {
		t.Fatal("尾斜杠 action 应可解析")
	}
	// %2B 解码回 +、字面 + 不当空格 —— 链接里嵌链接的关键
	if r := parseAfdURL("afd://download?url=https%3A%2F%2Fx%2Fa%2Bb.bin"); r == nil || r.URLs[0] != "https://x/a+b.bin" {
		t.Fatalf("+ 应保持字面: %+v", r)
	}
	// 片段 (#) 截掉不污染参数值
	if r := parseAfdURL("afd://download?url=https%3A%2F%2Fx%2Ff.bin#top"); r == nil || r.URLs[0] != "https://x/f.bin" {
		t.Fatalf("片段应截掉: %+v", r)
	}
	// 重复参数取首个
	if r := parseAfdURL("afd://download?url=https%3A%2F%2Fx%2Fa.bin&url=https%3A%2F%2Fx%2Fb.bin"); r == nil || r.URLs[0] != "https://x/a.bin" || len(r.URLs) != 1 {
		t.Fatalf("重复 url 应取首个: %+v", r)
	}
}

func TestAfdURL_NotAfd(t *testing.T) {
	for _, s := range []string{
		"",
		"   ",
		"http://x/f.bin",                  // 普通 URL
		"afd:/download?url=x",             // 少一个斜杠
		"afdproto://download?url=x",       // 前缀不对
		"afd",                             // 只剩协议头一半
		"afd://",                          // 空
		"afd://fetch?url=https%3A%2F%2Fx", // 未支持的 action 词
	} {
		if r := parseAfdURL(s); r != nil {
			t.Errorf("parseAfdURL(%q) 应为 nil, got %+v", s, r)
		}
	}
}

func TestAfdURL_MissingURL(t *testing.T) {
	for _, s := range []string{
		"afd://download",
		"afd://download/",
		"afd://download?name=x",  // 有 name 没 url
		"afd://download?url=",    // 空 url
		"afd://download?url=%20", // 解码后空白 = 空
		"afd://download?url=%zz", // 畸形编码 → 整条作废
	} {
		if r := parseAfdURL(s); r != nil {
			t.Errorf("parseAfdURL(%q) 应为 nil, got %+v", s, r)
		}
	}
}

func TestAfdURL_SchemeWhitelist(t *testing.T) {
	// 协议链接可被网页任意构造 → 非 http(s)/ftp 一律拒绝
	for _, s := range []string{
		"afd://download?url=file%3A%2F%2F%2FC%3A%2Fwin%2Fevil.exe",
		"afd://download?url=javascript%3Aalert(1)",
		"afd://download?url=smb%3A%2F%2Fhost%2Fshare",
		"afd://download?url=afd%3A%2F%2Fdownload", // 不许嵌套自身
	} {
		if r := parseAfdURL(s); r != nil {
			t.Errorf("非 http(s)/ftp 应拒绝: %q → %+v", s, r)
		}
	}
	for _, s := range []string{
		"afd://download?url=HTTP%3A%2F%2Fx%2Ff.bin", // scheme 大写
		"afd://download?url=ftp%3A%2F%2Fy%2Fg.zip",
	} {
		if r := parseAfdURL(s); r == nil {
			t.Errorf("白名单内应放行: %q", s)
		}
	}
}

func TestAfdURL_SilentIgnored(t *testing.T) {
	// 网页构造 afd://download?url=...&silent=1 想变相静默下载 → 必须无效
	for _, extra := range []string{
		"silent=1",
		"a=1",
		"n=1",
		"silent=true",
		"silent=1&dir=D%3A%5C", // 静默参数 + 正常参数混排
	} {
		req := parseAfdURL("afd://download?url=https%3A%2F%2Fx%2Ff.bin&" + extra)
		if req == nil {
			t.Fatalf("&%s 不应影响解析", extra)
		}
		if req.Silent {
			t.Fatalf("&%s 不得置静默 (drive-by 下载红线)", extra)
		}
	}
}

func TestCli_AfdArg(t *testing.T) {
	// 协议唤起: 整条 URL 是 argv[1] (可能带引号)
	req := mustReq(t, []string{"afd://download?url=https%3A%2F%2Fx%2Ff.bin"})
	if len(req.URLs) != 1 || req.URLs[0] != "https://x/f.bin" || req.Silent {
		t.Fatalf("req = %+v", req)
	}
	// 带引号的 argv 形式
	req = mustReq(t, []string{`"afd://download?url=https%3A%2F%2Fx%2Ff.bin"`})
	if len(req.URLs) != 1 || req.URLs[0] != "https://x/f.bin" {
		t.Fatalf("带引号 argv: %+v", req)
	}
	// name/dir 透传
	req = mustReq(t, []string{"afd://download?url=https%3A%2F%2Fx%2Ff.bin&name=out.bin&dir=D%3A%5CDL"})
	if req.Name != "out.bin" || req.Dir != `D:\DL` {
		t.Fatalf("req = %+v", req)
	}
}

func TestCli_AfdMixed(t *testing.T) {
	afd := "afd://download?url=https%3A%2F%2Fx%2Ff.bin"
	// 多条 afd 链接 → 多 URL
	req := mustReq(t, []string{afd, "afd://download?url=ftp%3A%2F%2Fy%2Fg.zip"})
	if len(req.URLs) != 2 || req.URLs[1] != "ftp://y/g.zip" {
		t.Fatalf("多条 afd 链接: %+v", req)
	}
	// 与 /p /f 混用 (dir/name 同一命名空间)
	req = mustReq(t, []string{"/p", "D:\\Download", afd, "/f", "n.bin"})
	if req.Dir != `D:\Download` || req.Name != "n.bin" {
		t.Fatalf("与 /p /f 混用: %+v", req)
	}
	// /d 值给了 afd 链接 → 展开并入而非当下载地址
	req = mustReq(t, []string{"/d", afd})
	if len(req.URLs) != 1 || req.URLs[0] != "https://x/f.bin" {
		t.Fatalf("/d afd 展开: %+v", req)
	}
	// /d= 内联形式同理
	req = mustReq(t, []string{"/d=" + afd})
	if len(req.URLs) != 1 || req.URLs[0] != "https://x/f.bin" {
		t.Fatalf("/d= 内联 afd: %+v", req)
	}
	// 坏 afd 链接 (缺 url) → 丢弃, 不产生请求
	if r := parseCliArgs([]string{"afd://download"}); r != nil {
		t.Fatalf("坏 afd 链接应为 nil, got %+v", r)
	}
	// /d 值给了坏 afd 链接 → 丢弃 (协议链接不当下载地址)
	if r := parseCliArgs([]string{"/d", "afd://download?url=javascript%3Aalert(1)"}); r != nil {
		t.Fatalf("坏 afd 链接经 /d 也应丢弃, got %+v", r)
	}
	// /a 是用户显式命令行意图 → 仍然静默 (afd 链接本身不可置静默, 但 /a 可以)
	req = mustReq(t, []string{"/a", afd})
	if !req.Silent {
		t.Fatal("/a 显式静默应保持")
	}
	// 网页构造的 silent 参数不能置静默
	req = mustReq(t, []string{"afd://download?url=https%3A%2F%2Fx%2Ff.bin&silent=1"})
	if req.Silent {
		t.Fatal("silent 参数不得置静默")
	}
}
