package uploader

import (
	"io"
	"sync/atomic"
)

// ProgressFunc 上传进度回调。transferred 单调不减，total 是文件总大小。
// 分片是并发上传的，回调可能来自多个 goroutine，实现方必须自己保证并发安全。
type ProgressFunc func(transferred, total int64)

// progressReader 包住待上传的文件，统计被读走的字节数。
//
// manager.Uploader 只有在 body 同时是 io.ReaderAt 和 io.ReadSeeker 时才会走
// 「按偏移并发读分片」的路径（不然要把每个分片缓存进内存），所以这三个接口都得转发。
// 统计的是「读出来准备发」的量，会比实际发出去的略微超前一点；分片重试还会重复计数，
// 所以对外回调时按 total 截断，进度条不会超过 100%。
type progressReader struct {
	src        readerAtSeeker
	total      int64
	read       atomic.Int64
	onProgress ProgressFunc
}

// readerAtSeeker 是 manager.Uploader 判定「可按偏移并发读」所需的接口集合。
type readerAtSeeker interface {
	io.Reader
	io.ReaderAt
	io.Seeker
}

func newProgressReader(src readerAtSeeker, total int64, onProgress ProgressFunc) *progressReader {
	return &progressReader{src: src, total: total, onProgress: onProgress}
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.src.Read(b)
	p.advance(n)
	return n, err
}

func (p *progressReader) ReadAt(b []byte, off int64) (int, error) {
	n, err := p.src.ReadAt(b, off)
	p.advance(n)
	return n, err
}

func (p *progressReader) Seek(offset int64, whence int) (int64, error) {
	return p.src.Seek(offset, whence)
}

func (p *progressReader) advance(n int) {
	if n <= 0 || p.onProgress == nil {
		return
	}
	transferred := p.read.Add(int64(n))
	if p.total > 0 && transferred > p.total {
		transferred = p.total
	}
	p.onProgress(transferred, p.total)
}
