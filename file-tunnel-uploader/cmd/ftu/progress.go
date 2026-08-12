package main

import (
	"fmt"
	"os"
	"sync"
	"time"
)

// progressInterval 两次进度刷新的最小间隔。回调是按每次读盘触发的，非常密集，
// 不节流的话终端会被刷屏。
const progressInterval = 500 * time.Millisecond

// progressPrinter 把上传进度刷在 stderr 的同一行上。
// 回调来自多个分片 goroutine，所以内部要自己加锁。
type progressPrinter struct {
	mu sync.Mutex
	// last 上次刷新的时刻，lastBytes 是那次显示的字节数
	last      time.Time
	lastBytes int64
	start     time.Time
	printed   bool
	finished  bool
}

func newProgressPrinter() *progressPrinter {
	now := time.Now()
	return &progressPrinter{start: now, last: now, lastBytes: -1}
}

// update 是 uploader.ProgressFunc，可以并发调用。
func (p *progressPrinter) update(transferred, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished || transferred == p.lastBytes {
		return
	}
	now := time.Now()
	// 传完的那一下必须打出来，不然进度条会停在 99%
	if now.Sub(p.last) < progressInterval && transferred < total {
		return
	}
	p.last = now
	p.lastBytes = transferred
	p.printed = true

	var percent float64
	if total > 0 {
		percent = float64(transferred) / float64(total) * 100
	}
	speed := float64(transferred) / now.Sub(p.start).Seconds()
	fmt.Fprintf(os.Stderr, "\r  %s / %s  %.1f%%  %s/s   ",
		humanSize(transferred), humanSize(total), percent, humanSize(int64(speed)))
}

// done 收尾：把进度那一行结束掉，之后的输出才不会跟它挤在一起。
// 上传一结束就要调（成功失败都算），可以重复调，只有第一次生效。
func (p *progressPrinter) done() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return
	}
	p.finished = true
	if p.printed {
		fmt.Fprintln(os.Stderr)
	}
}

// humanSize 把字节数变成人看得懂的样子。
func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 4; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTP"[exp])
}
