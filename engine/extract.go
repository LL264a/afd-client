package engine

// extract.go — 文本中提取下载链接 (剪贴板监视 / 批量导入共用)。

import (
	"regexp"
	"sort"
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
// v0.34.0: 结果按文本顺序输出 (旧版方括号匹配整体前置); 裸 IPv6 host
// 的收尾 ] 不再被当标点剥掉 (http://[::1] 旧版输出 http://[::1)。
func ExtractURLs(text string) []string {
	if text == "" {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	add := func(u string) bool {
		u = strings.TrimRight(u, ".,;:、。，'\"」』")
		// 括号配平: ( 比 ) 多时, 结尾的 ) 属于句子而不是 URL
		for strings.HasSuffix(u, ")") && strings.Count(u, "(") < strings.Count(u, ")") {
			u = strings.TrimSuffix(u, ")")
		}
		for strings.HasSuffix(u, "）") && strings.Count(u, "（") < strings.Count(u, "）") {
			u = strings.TrimSuffix(u, "）")
		}
		// v0.34.0: ] 同款配平 (裸 IPv6 host 的收尾 ] 是 URL 本体)
		for strings.HasSuffix(u, "]") && strings.Count(u, "[") < strings.Count(u, "]") {
			u = strings.TrimSuffix(u, "]")
		}
		if u == "" || seen[u] {
			return true
		}
		seen[u] = true
		out = append(out, u)
		return len(out) < 100
	}
	// 先抓 IPv6 方括号 host 链接, 抓过的地方用等长空格占位 (通用模式的
	// 截断产物不得混进来); 两组匹配按文本位置归并排序, 输出顺序 = 文本顺序。
	type located struct {
		start int
		u     string
	}
	var found []located
	rest := text
	for _, loc := range bracketURLPattern.FindAllStringIndex(text, -1) {
		found = append(found, located{loc[0], text[loc[0]:loc[1]]})
		rest = rest[:loc[0]] + strings.Repeat(" ", loc[1]-loc[0]) + rest[loc[1]:]
	}
	for _, loc := range urlPattern.FindAllStringIndex(rest, 200) {
		found = append(found, located{loc[0], rest[loc[0]:loc[1]]})
	}
	sort.Slice(found, func(i, j int) bool { return found[i].start < found[j].start })
	for _, f := range found {
		if !add(f.u) {
			break
		}
	}
	return out
}
