package task

import (
	"sync"
	"time"
)

// throttler 用来给高频回调限速：每 interval 最多放行一次。
// 上传分片是并发的，回调会来自多个 goroutine，所以内部加锁。
type throttler struct {
	interval time.Duration

	mu   sync.Mutex
	last time.Time
}

func newThrottler(interval time.Duration) *throttler {
	return &throttler{interval: interval}
}

// allow 返回本次是否放行。interval 为 0 时不限速。
func (t *throttler) allow() bool {
	if t.interval <= 0 {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	if !t.last.IsZero() && now.Sub(t.last) < t.interval {
		return false
	}
	t.last = now
	return true
}
