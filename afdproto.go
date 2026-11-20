package main

// afdproto.go — afd:// URL 协议解析 (v0.36.4, 浏览器接管的基座)。
//
// 链接形态:
//
//	afd://download?url=<urlencoded>&name=<urlencoded>&dir=<urlencoded>
//
//	  url  必填 (http/https/ftp 直链, 值必须 %XX 编码)
//	  name 可选 (指定文件名)
//	  dir  可选 (保存目录)
//
// 触发链路: 浏览器/其它程序点 afd:// 链接 → Windows 按 HKCU\Software\Classes\afd
// 的 shell\open\command 启动本 exe (注册见 afdproto_windows.go, 安装包/手动 .reg
// 同键) → 整条 URL 作为单个 argv 传入 → cli.go parseCliArgs 转 CLIRequest →
// 既有 frontend:ready / cli:add 交付链路 (非静默 = 确认对话框预填)。
//
// 安全铁律: Silent 永远 false。afd:// 可被任意网页构造触发 (变相 drive-by
// 下载 = 流量红线), 因此协议请求一律走用户确认对话框, 链接里带不带
// silent/a/n 之类参数都不生效 —— 解析结果不可能置静默。

import (
	"net/url"
	"strings"
)

// afdProtoScheme: 协议头 (大小写不敏感匹配)。
const afdProtoScheme = "afd://"

// afdProtoAction: 受支持的 action 词 (afd://download/...; 以后加新动作再说)。
const afdProtoAction = "download"

// isAfdURL: 是否 afd:// 协议链接 (仅前缀判断, 宽松; 是否有效看 parseAfdURL)。
// 供 cli.go 判断 "看着像协议链接但解析失败" 时决定丢弃还是当普通 URL。
func isAfdURL(raw string) bool {
	raw = strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), `"`))
	return len(raw) >= len(afdProtoScheme) && strings.EqualFold(raw[:len(afdProtoScheme)], afdProtoScheme)
}

// parseAfdURL: 解析 afd:// 链接 → CLIRequest。
// nil = 非 afd:// 前缀 / action 不对 / 缺 url 参数 / url 非 http(s)/ftp / 编码畸形。
// 无论输入如何, Silent 恒为 false (安全铁律, 见文件头)。
func parseAfdURL(raw string) *CLIRequest {
	// 协议唤起可能把 URL 连引号一起塞进 argv ("...")、带首尾空白 —— 先剥掉
	raw = strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), `"`))
	if !isAfdURL(raw) {
		return nil
	}
	rest := raw[len(afdProtoScheme):]
	if h := strings.IndexByte(rest, '#'); h >= 0 {
		rest = rest[:h] // 浏览器本不该带片段, 防御性去掉 (免得污染参数值)
	}
	// action 词 + 查询串: afd://download?url=... (容忍 afd://download/?url=...)
	var query string
	if q := strings.IndexByte(rest, '?'); q >= 0 {
		query, rest = rest[q+1:], rest[:q]
	}
	if action := strings.TrimSuffix(rest, "/"); action == "" || !strings.EqualFold(action, afdProtoAction) {
		return nil
	}
	if query == "" {
		return nil // 连参数都没有, url 必缺
	}
	qv := parseAfdQuery(query)
	if qv == nil {
		return nil
	}
	get := func(key string) string { return strings.TrimSpace(qv[key]) }
	rawURL := get("url")
	if rawURL == "" || !afdURLSchemeOK(rawURL) {
		return nil
	}
	return &CLIRequest{
		URLs: []string{rawURL},
		Dir:  get("dir"),
		Name: get("name"),
		// 安全铁律: Silent 恒 false —— 网页可触发 afd://, 一律走确认对话框
		Silent: false,
	}
}

// parseAfdQuery: 查询串 (k=v&k2=v2) → map (取首次出现的值)。
// 值按 RFC 3986 语义解码 (PathUnescape: 解 %XX, "+" 保持字面) —— 协议链接
// 里嵌的是完整下载地址, "+" 不能被当空格, 否则带加号的链接会被改写坏。
// 返回 nil = 存在畸形 %XX (spec 要求调用方 urlencode, 不猜不救)。
func parseAfdQuery(query string) map[string]string {
	m := map[string]string{}
	for _, kv := range strings.Split(query, "&") {
		if kv == "" {
			continue
		}
		key, val := kv, ""
		if eq := strings.IndexByte(kv, '='); eq >= 0 {
			key, val = kv[:eq], kv[eq+1:]
		}
		if key == "" {
			continue // "无键=有值" (&=x) 畸形项跳过; 裸参数名 (无 =) 走空值保留
		}
		decoded, err := url.PathUnescape(val)
		if err != nil {
			return nil
		}
		key = strings.ToLower(key) // 参数名大小写不敏感 (?URL= 同 ?url=)
		if _, dup := m[key]; !dup {
			m[key] = decoded
		}
	}
	return m
}

// afdURLSchemeOK: 下载地址的 scheme 白名单 (http/https/ftp)。
// 协议链接可被网页任意构造, file:// / javascript: 等一律拒绝 —— afd://
// 只许用来发起下载, 不许当任意 URI 的跳板。
func afdURLSchemeOK(u string) bool {
	lower := strings.ToLower(u)
	for _, p := range []string{"http://", "https://", "ftp://"} {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}
