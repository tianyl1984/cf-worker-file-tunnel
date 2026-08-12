package uploader

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-uploader/internal/config"
)

// 用一个假的 S3 endpoint 走一遍完整上传，确认路径风格、Content-Disposition 与进度回调都对。
// 小文件走的是单次 PutObject，不会触发分片。
func TestUpload(t *testing.T) {
	var gotPath, gotDisposition, gotContentType atomic.Value
	var gotBytes atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		gotBytes.Store(n)
		gotPath.Store(r.URL.Path)
		gotDisposition.Store(r.Header.Get("Content-Disposition"))
		gotContentType.Store(r.Header.Get("Content-Type"))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	content := []byte("hello r2")
	local := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(local, content, 0o600); err != nil {
		t.Fatalf("写临时文件失败: %v", err)
	}

	up, err := New(context.Background(), config.R2Config{
		Endpoint:        srv.URL,
		Bucket:          "bkt",
		AccessKeyID:     "ak",
		SecretAccessKey: "sk",
		KeyPrefix:       "files",
		PublicBaseURL:   "https://files.example.com",
		PartSize:        16 << 20,
		Concurrency:     4,
	})
	if err != nil {
		t.Fatalf("创建 Uploader 失败: %v", err)
	}

	var progressed atomic.Int64
	key := up.BuildKey("hello.txt")
	err = up.Upload(context.Background(), UploadInput{
		LocalPath:  local,
		Key:        key,
		Filename:   "hello.txt",
		OnProgress: func(transferred, total int64) { progressed.Store(transferred) },
	})
	if err != nil {
		t.Fatalf("上传失败: %v", err)
	}

	// UsePathStyle，所以桶名在路径里而不是域名里
	if got, want := gotPath.Load(), "/bkt/files/hello.txt"; got != want {
		t.Errorf("请求路径 = %v, 期望 %v", got, want)
	}
	if got := gotBytes.Load(); got != int64(len(content)) {
		t.Errorf("收到 %d 字节, 期望 %d", got, len(content))
	}
	if got := progressed.Load(); got != int64(len(content)) {
		t.Errorf("进度回调停在 %d, 期望 %d", got, len(content))
	}
	// 文件是直接从桶下载的，这个头必须在上传时写死，否则浏览器会内联打开
	if got, ok := gotDisposition.Load().(string); !ok || got == "" {
		t.Errorf("Content-Disposition 没带上: %v", gotDisposition.Load())
	}
	if got, ok := gotContentType.Load().(string); !ok || got == "" {
		t.Errorf("Content-Type 没带上: %v", gotContentType.Load())
	}
}

// 桶返回错误时，错误信息里要能看到 HTTP 状态码，方便排查鉴权/桶名问题。
func TestUploadError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	local := filepath.Join(t.TempDir(), "a.bin")
	if err := os.WriteFile(local, []byte("x"), 0o600); err != nil {
		t.Fatalf("写临时文件失败: %v", err)
	}

	up, err := New(context.Background(), config.R2Config{
		Endpoint: srv.URL, Bucket: "bkt", AccessKeyID: "ak", SecretAccessKey: "sk",
		PartSize: 16 << 20, Concurrency: 4,
	})
	if err != nil {
		t.Fatalf("创建 Uploader 失败: %v", err)
	}
	err = up.Upload(context.Background(), UploadInput{LocalPath: local, Key: "a.bin"})
	if err == nil {
		t.Fatal("桶返回 403 时应该报错")
	}
	if !strings.Contains(err.Error(), "403") {
		t.Errorf("错误信息里应该带上状态码: %v", err)
	}
}
