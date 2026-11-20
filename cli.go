package main

// cli.go — 命令行接口 (v0.36.3, IDM 同款参数)。
//
// 用法 (大小写不敏感, 兼容 -x 与 /x=value 两种形式):
//
//	afd-client.exe /d <url> [/p <目录>] [/f <文件名>] [/a] [/n]
//	  /d  下载链接 (可多次出现 → 多任务)
//	  /p  保存目录 (静默添加时生效; 对话框路径作为预填)
//	  /f  指定文件名 (仅单链接生效, 多链接各自取名)
//	  /a  免确认直接添加 (静默)
//	  /n  静默模式 (同 /a)
//
// 单实例架构下的交付路径: 首实例启动 → os.Args 直接生效; 已有实例运行时
// → 新进程解析参数后经本地回环端口转发给首实例 (见 singleinstance_windows.go),
// 首实例经 "cli:add" Wails 事件交付前端 (静默=直接建任务, 非静默=预填对话框)。
//
// v0.36.4: 另支持 afd:// 协议链接参数 (浏览器/其它程序经 URL 协议唤起,
// Windows 把整条链接作为单个 argv 传入) —— 解析见 afdproto.go, 安全铁律
// 是协议链接永远非静默。

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
)

// CLIRequest: 一次命令行下载请求。
type CLIRequest struct {
	URLs   []string `json:"urls"`
	Dir    string   `json:"dir,omitempty"`
	Name   string   `json:"name,omitempty"`
	Silent bool     `json:"silent,omitempty"`
}

// cliKnownFlags: 已知参数名 (判断 "flag=value" 内联形式时, 避免把 URL 里的
// "=" 误当赋值分隔符 —— 如 /d https://x?f=1)。
var cliKnownFlags = map[string]bool{
	"d": true, "url": true, "p": true, "path": true, "dir": true,
	"f": true, "name": true, "out": true,
	"a": true, "n": true, "silent": true,
}

// parseCliArgs: 解析参数 → 请求 (无 /d 返回 nil = 普通启动/唤窗)。
// 未知参数忽略 (不吞其值 —— 只吞已知参数的值, IDM 同语义)。
func parseCliArgs(args []string) *CLIRequest {
	req := &CLIRequest{}
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		// v0.36.4: afd:// 协议链接 (协议唤起时 Windows 把整条 URL 作为单个
		// argv 传入, 可能带引号) → 转成请求并入 (永远非静默, 见 afdproto.go)。
		if r := parseAfdURL(a); r != nil {
			mergeAfdReq(req, r)
			continue
		}
		if a == "" || (!strings.HasPrefix(a, "/") && !strings.HasPrefix(a, "-")) {
			continue
		}
		body := strings.TrimLeft(a, "/-")
		if body == "" {
			continue
		}
		// "flag=value" 内联形式: 仅当 flag 是已知参数名才按赋值拆分
		flag, inlineVal := body, ""
		if eq := strings.Index(body, "="); eq > 0 {
			lower := strings.ToLower(body[:eq])
			if cliKnownFlags[lower] {
				flag = body[:eq]
				inlineVal = strings.TrimSpace(body[eq+1:])
			}
		}
		lower := strings.ToLower(flag)
		// 带值参数: 优先内联值, 否则吞下一个参数 (下一个若是参数则不吞)
		takeValue := func() string {
			if inlineVal != "" {
				return inlineVal
			}
			if i+1 < len(args) {
				next := strings.TrimSpace(args[i+1])
				if next != "" && !strings.HasPrefix(next, "/") && !strings.HasPrefix(next, "-") {
					i++
					return next
				}
			}
			return ""
		}
		switch lower {
		case "d", "url":
			if u := takeValue(); u != "" {
				if r := parseAfdURL(u); r != nil {
					// v0.36.4: /d 值给了 afd:// 链接 → 展开并入 (含 name/dir)
					mergeAfdReq(req, r)
				} else if !isAfdURL(u) {
					req.URLs = append(req.URLs, u)
				}
				// 看着是 afd:// 链接但解析失败 → 丢弃 (协议链接不当下载地址)
			}
		case "p", "path", "dir":
			req.Dir = takeValue()
		case "f", "name", "out":
			req.Name = takeValue()
		case "a", "n", "silent":
			req.Silent = true
		}
	}
	if len(req.URLs) == 0 {
		return nil
	}
	// /f 仅对单链接生效 (多链接各自取名, IDM 同语义)
	if len(req.URLs) > 1 {
		req.Name = ""
	}
	return req
}

// mergeAfdReq: 把 afd:// 解析出的请求并入当前请求 (v0.36.4)。
// dir/name 与 /p /f 同一命名空间: 后到者得, afd 链接没带的字段不覆盖。
// r.Silent 恒 false (安全铁律) —— 不动 req.Silent: 协议链接本身永远不能
// 置静默; 命令行 /a 是用户显式意图, 仍然生效。
func mergeAfdReq(req, r *CLIRequest) {
	if req == nil || r == nil {
		return
	}
	req.URLs = append(req.URLs, r.URLs...)
	if r.Dir != "" {
		req.Dir = r.Dir
	}
	if r.Name != "" {
		req.Name = r.Name
	}
}

// cliStartupReq: 首实例启动时的命令行请求 (main 设置; app.startup 在前端
// 就绪后经 "cli:add" 事件下发 —— 免事件时序问题)。
var cliStartupReq *CLIRequest

// v0.36.3: IPC 转发的请求在前端就绪前可能先到 (A 刚启动 B 立刻转发) ——
// Wails 事件无持久化, 未就绪时 emit 会丢 → 进 pending 队列, ready 后冲账。
var (
	cliPendingMu  sync.Mutex
	cliPending    []*CLIRequest
	cliReadyStore bool
)

// cliDeliver: 前端已就绪 → 立即 emit; 未就绪 → 入队 (ready 时统一冲账)。
// emit 由调用方注入 (app.startup 闭包), 避免本文件依赖 wails 运行时。
func cliDeliver(req CLIRequest, emit func(CLIRequest)) {
	cliPendingMu.Lock()
	defer cliPendingMu.Unlock()
	if cliReadyStore {
		emit(req)
		return
	}
	cliPending = append(cliPending, &req)
}

// cliMarkReady: 前端就绪 → 冲账所有积压请求 (首实例启动请求 + IPC 队列)。
func cliMarkReady(emit func(CLIRequest)) {
	cliPendingMu.Lock()
	defer cliPendingMu.Unlock()
	cliReadyStore = true
	if cliStartupReq != nil {
		emit(*cliStartupReq)
		cliStartupReq = nil
	}
	for _, r := range cliPending {
		emit(*r)
	}
	cliPending = nil
}

// loadCliRequest: 从 os.Args 解析 (main 调用一次)。
func loadCliRequest() *CLIRequest {
	cliStartupReq = parseCliArgs(os.Args[1:])
	return cliStartupReq
}

// cliIpcMessage: 命令请求 → IPC 行 (nil = "show" 普通唤窗, v0.35 前的协议)。
func cliIpcMessage(req *CLIRequest) string {
	if req == nil {
		return "show"
	}
	b, err := json.Marshal(req)
	if err != nil {
		return "show"
	}
	return "add\t" + string(b)
}

// parseCliIpcMessage: IPC 行 → 请求 (非 "add\t" 行或坏 JSON → nil)。
func parseCliIpcMessage(line string) *CLIRequest {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "add\t") {
		return nil
	}
	var req CLIRequest
	if json.Unmarshal([]byte(line[4:]), &req) != nil || len(req.URLs) == 0 {
		return nil
	}
	return &req
}
