package engine

// extract.go — 文本中提取下载链接 (剪贴板监视 / 批量导入共用)。

import (
	"regexp"
	"strings"
)

// urlPattern: http(s) 链接 (截断于空白/常见结束标点/括号)。
var urlPattern = regexp.MustCompile(`https?://[^\s<>"'）】\]]+`)

// bracketURLPattern: IPv6 方括号 host 的链接 (v0.33.0) —— 通用模式把 ]
// 当截断符, http://[2001:db8::1]:8080/f.bin 会被断成 http://[2001:db8。
// 先抓方括号 host 完整链接并占位, 再对剩余文本跑通用模式。
var bracketURLPattern = regexp.MustCompile(`https?://\[[^\]\s]+\](?::\d+)?[^\s<>"'）】]*`)

// ExtractURLs: 从一段文本里提取去重后的下载链接 (上限 100 条)。
// 行尾标点 (句号/逗号/引号) 会被剥掉 —— 用户从聊天/网页里复制的链接
// 经常带着这些尾巴; 右括号只在**不成对**时剥 (Wikipedia 类带括号的
// 合法路径要保住)。
func ExtractURLs(text string) []string {
	if text == "" {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	add := func(u string) bool {
		u = strings.TrimRight(u, ".,;:、。，'\"」』]")
		// 括号配平: ( 比 ) 多时, 结尾的 ) 属于句子而不是 URL
		for strings.HasSuffix(u, ")") && strings.Count(u, "(") < strings.Count(u, ")") {
			u = strings.TrimSuffix(u, ")")
		}
		for strings.HasSuffix(u, "）") && strings.Count(u, "（") < strings.Count(u, "）") {
			u = strings.TrimSuffix(u, "）")
		}
		if u == "" || seen[u] {
			return true
		}
		seen[u] = true
		out = append(out, u)
		return len(out) < 100
	}
	// 先抓 IPv6 方括号 host 链接, 抓过的地方用占位符替换 (通用模式的
	// 截断产物不得混进来)。
	rest := text
	for _, loc := range bracketURLPattern.FindAllStringIndex(text, -1) {
		if !add(text[loc[0]:loc[1]]) {
			return out
		}
		rest = rest[:loc[0]] + strings.Repeat(" ", loc[1]-loc[0]) + rest[loc[1]:]
	}
	for _, u := range urlPattern.FindAllString(rest, 200) {
		if !add(u) {
			break
		}
	}
	return out
}
