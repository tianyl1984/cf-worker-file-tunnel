package uploader

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestProgressReaderCountsAndClamps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.bin")
	if err := os.WriteFile(path, make([]byte, 100), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var mu sync.Mutex
	var last, total int64
	pr := newProgressReader(f, 100, func(transferred, tot int64) {
		mu.Lock()
		defer mu.Unlock()
		last, total = transferred, tot
	})

	buf := make([]byte, 40)
	if _, err := pr.ReadAt(buf, 0); err != nil {
		t.Fatalf("ReadAt: %v", err)
	}
	if last != 40 || total != 100 {
		t.Fatalf("读 40 字节后应上报 40/100, 得到 %d/%d", last, total)
	}
	// 分片重试会重复读同一段，累计值不能超过文件总大小
	for i := 0; i < 5; i++ {
		if _, err := pr.ReadAt(buf, 0); err != nil {
			t.Fatalf("ReadAt: %v", err)
		}
	}
	if last != 100 {
		t.Fatalf("重复读之后应截断到 100, 得到 %d", last)
	}
}

func TestProgressReaderSeekPassthrough(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.bin")
	if err := os.WriteFile(path, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	pr := newProgressReader(f, 10, nil)
	// manager.Uploader 靠 Seek(0, io.SeekEnd) 判断文件大小，必须原样透传
	if got, err := pr.Seek(0, 2); err != nil || got != 10 {
		t.Fatalf("Seek 到末尾应返回 10, 得到 %d, %v", got, err)
	}
}
