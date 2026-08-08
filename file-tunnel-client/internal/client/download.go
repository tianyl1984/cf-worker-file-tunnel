package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// partSuffix 下载中的临时后缀。先写它再改名，中断了不会留下一个看着完整的半截文件。
const partSuffix = ".part"

// Download 把 rawURL 指向的文件下载到 dst。
//
// 地址是 R2 的公开地址，**不带 token**——桶本来就是公开的，带上反而可能被签名校验挡掉。
// onProgress 可为 nil；它在每次读到数据时被调用，调用方自己按需节流。
// 返回写入的字节数。
func (c *Client) Download(ctx context.Context, rawURL, dst string, onProgress func(transferred, total int64)) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, fmt.Errorf("构造下载请求: %w", err)
	}
	resp, err := c.file.Do(req)
	if err != nil {
		return 0, fmt.Errorf("下载 %s: %w", rawURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("下载 %s: HTTP %d（桶没开公开访问，或对象已被清理）", rawURL, resp.StatusCode)
	}

	tmp := dst + partSuffix
	f, err := os.Create(tmp)
	if err != nil {
		return 0, fmt.Errorf("创建 %s: %w", tmp, err)
	}

	written, err := io.Copy(f, &progressReader{r: resp.Body, total: resp.ContentLength, cb: onProgress})
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		// 半截文件留着没用，删掉免得下次误当成完整文件
		os.Remove(tmp)
		return written, fmt.Errorf("写入 %s: %w", tmp, err)
	}
	// Content-Length 对不上说明传输被截断了，宁可报错也别交出一个坏文件
	if resp.ContentLength > 0 && written != resp.ContentLength {
		os.Remove(tmp)
		return written, fmt.Errorf("下载不完整: 收到 %d 字节，应为 %d 字节", written, resp.ContentLength)
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return written, fmt.Errorf("重命名 %s -> %s: %w", tmp, dst, err)
	}
	return written, nil
}

// progressReader 包一层 Reader，边读边回报进度。
type progressReader struct {
	r     io.Reader
	total int64
	read  int64
	cb    func(transferred, total int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.read += int64(n)
	if p.cb != nil && n > 0 {
		p.cb(p.read, p.total)
	}
	return n, err
}

// FilenameFromURL 从下载地址推断本地文件名，推不出来时返回 "download"。
func FilenameFromURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "download"
	}
	name := path.Base(u.Path)
	if unescaped, err := url.PathUnescape(name); err == nil {
		name = unescaped
	}
	name = strings.TrimSpace(name)
	// 路径分隔符会让文件跑到别的目录去，挡掉
	if name == "" || name == "." || name == "/" || strings.ContainsRune(name, filepath.Separator) {
		return "download"
	}
	return name
}
