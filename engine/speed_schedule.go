package engine

// speed_schedule.go — v0.18.0: 计划限速 (IDM 的速度限制计划)。
//
// 规则文本 (每行一条, # 注释, 空行忽略):
//
//	09:00-18:00 2      工作时间 2 MB/s
//	22:00-08:00 0      夜间不限 (跨午夜, 22 点到次日 8 点)
//
// 语义: 配置了计划即**完全接管**全局限速 —— 命中规则用规则速率,
// 没命中 = 不限 (全局 speed_limit_mbps 不参与, 语义可预期)。
// 引擎 30s 巡回按钟点换令牌桶, 只在生效值变化时换 (重建令牌桶会
// 重置桶 → 突发, 不能每 tick 都换)。

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// speedRule: 单条计划限速规则 (分钟数 0-1439)。
type speedRule struct {
	startMin int
	endMin   int
	mbps     int
	crosses  bool // end <= start → 跨午夜 (如 22:00-08:00)
}

func parseHHMM(s string) (int, bool) {
	// v0.33.0: Sscanf → 严格分段解析 —— 旧版 "10:10abc" "1:2:3" 这类尾巴
	// 被静默接受 (Sscanf 只管前缀)。
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, false
	}
	h, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	m, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil {
		return 0, false
	}
	if h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// parseSpeedSchedule: 解析规则文本。坏行跳过 (宽容 —— 用户半路编辑
// 不至于整体失效); 全坏 = 空计划 (回落全局限速)。
func parseSpeedSchedule(text string) []speedRule {
	var rules []speedRule
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// 形如 "09:00-18:00 2" (速率缺省 = 0 不限)
		parts := strings.Fields(line)
		if len(parts) < 2 {
			continue
		}
		span := strings.SplitN(parts[0], "-", 2)
		if len(span) != 2 {
			continue
		}
		start, ok1 := parseHHMM(strings.TrimSpace(span[0]))
		end, ok2 := parseHHMM(strings.TrimSpace(span[1]))
		if !ok1 || !ok2 {
			continue
		}
		if start == end {
			// v0.33.0: 零长度窗口 ("10:10-10:10") —— 旧版 end<=start 判成
			// 跨午夜全天生效, 与书写直觉相反; 视为无效行跳过 (想要全天用
			// 00:00-23:59)。
			continue
		}
		// v0.33.0: Sscanf → ParseFloat 取整 —— 旧版 "2.5" 被静默截成 2
		// (限速档悄悄错一半)。
		f, err := strconv.ParseFloat(parts[1], 64)
		if err != nil {
			continue
		}
		if f < 0 {
			f = 0
		}
		mbps := int(math.Round(f))
		if mbps > 20000 {
			mbps = 20000
		}
		rules = append(rules, speedRule{startMin: start, endMin: end, mbps: mbps, crosses: end < start})
	}
	return rules
}

// effectiveSpeedMBps: 当前时刻的生效限速 (MB/s)。无命中 = 0 (不限)。
func effectiveSpeedMBps(rules []speedRule, now time.Time) int {
	cur := now.Hour()*60 + now.Minute()
	for _, r := range rules {
		if r.crosses {
			if cur >= r.startMin || cur < r.endMin {
				return r.mbps
			}
		} else if cur >= r.startMin && cur < r.endMin {
			return r.mbps
		}
	}
	return 0
}

// parseHeaderLines: 解析 "Key: Value" 每行一条的请求头文本 (v0.20.0
// 站点认证)。坏行跳过; Key 大小写规范化交给 http.Header.Set。
func parseHeaderLines(text string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.Index(line, ":")
		if i <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:i])
		v := strings.TrimSpace(line[i+1:])
		if k == "" || v == "" {
			continue
		}
		out[k] = v
	}
	return out
}
