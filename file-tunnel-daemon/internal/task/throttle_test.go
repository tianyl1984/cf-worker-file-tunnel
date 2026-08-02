package task

import (
	"sync"
	"testing"
	"time"
)

func TestThrottlerLimitsRate(t *testing.T) {
	th := newThrottler(50 * time.Millisecond)
	if !th.allow() {
		t.Fatal("第一次应放行")
	}
	if th.allow() {
		t.Fatal("间隔内的第二次应被拦下")
	}
	time.Sleep(60 * time.Millisecond)
	if !th.allow() {
		t.Fatal("超过间隔后应重新放行")
	}
}

func TestThrottlerZeroInterval(t *testing.T) {
	th := newThrottler(0)
	for i := 0; i < 3; i++ {
		if !th.allow() {
			t.Fatal("间隔为 0 时不限速")
		}
	}
}

func TestThrottlerConcurrent(t *testing.T) {
	// 上传分片是并发的，allow 会被多个 goroutine 同时调用
	th := newThrottler(time.Hour)
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed := 0
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if th.allow() {
				mu.Lock()
				allowed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if allowed != 1 {
		t.Fatalf("一小时间隔内只应放行 1 次, 实际 %d 次", allowed)
	}
}
