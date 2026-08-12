package main

import "testing"

func TestHumanSize(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{1024, "1.0 KiB"},
		{1536, "1.5 KiB"},
		{16 << 20, "16.0 MiB"},
		{3 << 30, "3.0 GiB"},
	}
	for _, c := range cases {
		if got := humanSize(c.in); got != c.want {
			t.Errorf("humanSize(%d) = %q, 期望 %q", c.in, got, c.want)
		}
	}
}

// 节流之下，最后一次（传完）必须打出来，否则进度会停在 99%。
func TestProgressPrinterFinalTick(t *testing.T) {
	p := newProgressPrinter()
	p.update(1, 100) // 第一次会打，之后进入节流窗口
	p.update(50, 100)
	if p.last.IsZero() {
		t.Fatal("进度没被记录")
	}
	before := p.last
	p.update(100, 100)
	if !p.last.After(before) {
		t.Error("传完的那一次被节流掉了")
	}
}
