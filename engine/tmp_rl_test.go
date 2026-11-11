package engine

import (
	"context"
	"testing"
	"time"
)

func TestTmpRateLimiter(t *testing.T) {
	rl := NewRateLimiter(1 << 20) // 1MB/s
	start := time.Now()
	ctx := context.Background()
	total := int64(0)
	for total < 4<<20 {
		if err := rl.Wait(ctx, 32<<10); err != nil {
			t.Fatal(err)
		}
		total += 32 << 10
	}
	t.Logf("4MB @1MB/s: %v (%.2f MB/s)", time.Since(start).Round(time.Millisecond), float64(total)/1048576/time.Since(start).Seconds())
}
