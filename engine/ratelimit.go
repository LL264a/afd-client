package engine

// ratelimit.go — 令牌桶限速器 (全局下载速度上限)。
//
// 移植自服务端 internal/downloader/ratelimit.go (同一套坑都填过):
//   - burst 下限 64KB: 单次读可达 64KB, burst 更小时 Wait(n>burst) 永远
//     凑不齐令牌 → 死循环;
//   - n 超过 burst: 直接抬 burst, 否则 refill 钳在 burst、deficit 恒定,
//     livelock 到 ctx 取消;
//   - rate/burst 快照必须持锁读 (与 SetRate 的锁内写构成 data race)。

import (
	"context"
	"sync"
	"time"
)

// minBurst: burst 下限 (64KB)。
const minBurst = 64 << 10

// RateLimiter: 令牌桶 (rate=0 表示不限速, Wait 直通)。
type RateLimiter struct {
	rate     int64 // bytes/s (0 = 不限)
	burst    int64
	tokens   int64
	lastTime time.Time
	mu       sync.Mutex
}

// NewRateLimiter: 创建限速器 (rate ≤ 0 = 不限速)。
func NewRateLimiter(rate int64) *RateLimiter {
	if rate < 0 {
		rate = 0
	}
	burst := rate
	if burst < minBurst {
		burst = minBurst
	}
	return &RateLimiter{rate: rate, burst: burst, tokens: burst, lastTime: time.Now()}
}

// SetRate: 调整速率 (0 = 不限)。运行中热生效, 影响所有任务。
func (r *RateLimiter) SetRate(rate int64) {
	if rate < 0 {
		rate = 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rate = rate
	if rate == 0 {
		return
	}
	if rate > r.burst {
		r.burst = rate
	}
	if r.tokens > r.burst {
		r.tokens = r.burst
	}
}

// Wait: 消费 n 个字节的配额 (不足则阻塞等待), ctx 取消时提前返回。
func (r *RateLimiter) Wait(ctx context.Context, n int64) error {
	// 快照持锁 (与 SetRate 并发安全)
	r.mu.Lock()
	rate := r.rate
	burst := r.burst
	r.mu.Unlock()
	if rate <= 0 || n <= 0 {
		return nil
	}
	// n 超过 burst: 分片消费 (burst 快照 —— 循环条件锁外读会撕裂)
	for n > burst {
		if err := r.waitLocked(ctx, burst); err != nil {
			return err
		}
		n -= burst
	}
	return r.waitLocked(ctx, n)
}

func (r *RateLimiter) waitLocked(ctx context.Context, n int64) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		r.mu.Lock()
		now := time.Now()
		elapsed := now.Sub(r.lastTime)
		r.lastTime = now
		r.tokens += int64(float64(r.rate) * elapsed.Seconds())
		if r.tokens > r.burst {
			r.tokens = r.burst
		}
		if r.tokens >= n {
			r.tokens -= n
			r.mu.Unlock()
			return nil
		}
		deficit := n - r.tokens
		waitTime := time.Duration(float64(deficit) / float64(r.rate) * float64(time.Second))
		if waitTime < time.Millisecond {
			waitTime = time.Millisecond
		}
		r.mu.Unlock()

		timer := time.NewTimer(waitTime)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
