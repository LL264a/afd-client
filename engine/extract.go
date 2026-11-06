package engine

// extract.go — 文本中提取下载链接 (剪贴板监视 / 批量导入共用)。

import (
	"regexp"
	"strings"
)

// urlPattern: http(s) 链接 (截断于空白/常见结束标点/括号)。
var urlPattern = regexp.MustCompile(`https?://[^\s<>"'）】\]]+`)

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
	for _, u := range urlPattern.FindAllString(text, 200) {
		u = strings.TrimRight(u, ".,;:、。，'\"」』]")
		// 括号配平: ( 比 ) 多时, 结尾的 ) 属于句子而不是 URL
		for strings.HasSuffix(u, ")") && strings.Count(u, "(") < strings.Count(u, ")") {
			u = strings.TrimSuffix(u, ")")
		}
		for strings.HasSuffix(u, "）") && strings.Count(u, "（") < strings.Count(u, "）") {
			u = strings.TrimSuffix(u, "）")
		}
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, u)
		if len(out) >= 100 {
			break
		}
	}
	return out
}
