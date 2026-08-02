// Package downloader 负责把源地址的文件下载到本地临时文件。
// 落盘而不是流式转发，是为了拿到准确大小、支持 R2 分片上传，并让下载失败不污染对象存储。
package downloader

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/config"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/protocol"
)

// Result 是一次下载的产物。调用方用完必须调用 Cleanup 删除临时文件。
type Result struct {
	// Path 临时文件路径。
	Path string
	// Size 实际下载字节数。
	Size int64
	// ContentType 源站返回的 MIME 类型，可能为空。
	ContentType string
}

// Cleanup 删除临时文件，重复调用安全。
func (r *Result) Cleanup() {
	if r == nil || r.Path == "" {
		return
	}
	_ = os.Remove(r.Path)
}

// ProgressFunc 下载进度回调。total 为 0 表示源站未返回 Content-Length。
type ProgressFunc func(transferred, total int64)

// Downloader 按配置执行下载。并发安全。
type Downloader struct {
	cfg    config.DownloadConfig
	client *http.Client
}

// New 创建 Downloader。
func New(cfg config.DownloadConfig) *Downloader {
	return &Downloader{
		cfg: cfg,
		client: &http.Client{
			// 整体超时由 ctx 控制，这里只限制响应头阶段，避免连接被挂死。
			Transport: &http.Transport{
				ResponseHeaderTimeout: 60 * time.Second,
				Proxy:                 http.ProxyFromEnvironment,
			},
		},
	}
}

// Download 下载 task.URL 到临时文件。ctx 取消时立即中止并清理。
func (d *Downloader) Download(ctx context.Context, task *protocol.Task, onProgress ProgressFunc) (*Result, error) {
	if d.cfg.Timeout.Std() > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d.cfg.Timeout.Std())
		defer cancel()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, task.URL, nil)
	if err != nil {
		return nil, fmt.Errorf("构造请求: %w", err)
	}
	req.Header.Set("User-Agent", d.cfg.UserAgent)
	for k, v := range task.Headers {
		req.Header.Set(k, v)
	}

	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求源站: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("源站返回 HTTP %d", resp.StatusCode)
	}

	maxBytes := task.MaxBytes
	if maxBytes <= 0 {
		maxBytes = d.cfg.MaxBytes
	}
	total := resp.ContentLength
	if total < 0 {
		total = 0
	}
	if maxBytes > 0 && total > maxBytes {
		return nil, fmt.Errorf("文件大小 %d 超过上限 %d", total, maxBytes)
	}

	tmp, err := os.CreateTemp(d.tempDir(), "ftd-*.part")
	if err != nil {
		return nil, fmt.Errorf("创建临时文件: %w", err)
	}
	result := &Result{Path: tmp.Name(), ContentType: resp.Header.Get("Content-Type")}

	written, err := d.copy(ctx, tmp, resp.Body, total, maxBytes, onProgress)
	closeErr := tmp.Close()
	if err != nil {
		result.Cleanup()
		return nil, err
	}
	if closeErr != nil {
		result.Cleanup()
		return nil, fmt.Errorf("关闭临时文件: %w", closeErr)
	}
	result.Size = written
	return result, nil
}

// copy 边拷贝边上报进度，并在超过上限时中止。
func (d *Downloader) copy(ctx context.Context, dst io.Writer, src io.Reader, total, maxBytes int64, onProgress ProgressFunc) (int64, error) {
	buf := make([]byte, 256<<10)
	var written int64
	lastReport := time.Now()

	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		n, readErr := src.Read(buf)
		if n > 0 {
			if maxBytes > 0 && written+int64(n) > maxBytes {
				return written, fmt.Errorf("下载中止：已超过大小上限 %d", maxBytes)
			}
			if _, err := dst.Write(buf[:n]); err != nil {
				return written, fmt.Errorf("写入临时文件: %w", err)
			}
			written += int64(n)
			if onProgress != nil && time.Since(lastReport) >= d.cfg.ProgressInterval.Std() {
				onProgress(written, total)
				lastReport = time.Now()
			}
		}
		if readErr == io.EOF {
			if onProgress != nil {
				onProgress(written, total)
			}
			return written, nil
		}
		if readErr != nil {
			return written, fmt.Errorf("读取源站响应: %w", readErr)
		}
	}
}

func (d *Downloader) tempDir() string {
	if d.cfg.TempDir == "" {
		return ""
	}
	// 目录不存在时退回系统临时目录，避免每个任务都失败。
	if err := os.MkdirAll(d.cfg.TempDir, 0o755); err != nil {
		return ""
	}
	return filepath.Clean(d.cfg.TempDir)
}
