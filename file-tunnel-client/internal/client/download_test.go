package client

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestFilenameFromURL(t *testing.T) {
	cases := map[string]string{
		"https://files.example.com/files/direct-1/movie.mp4":      "movie.mp4",
		"https://files.example.com/files/direct-1/%E4%B8%AD.zip":  "中.zip",
		"https://files.example.com/files/direct-1/nginx_1.27.tar": "nginx_1.27.tar",
		"https://files.example.com/":                              "download",
		"https://files.example.com/a/b/c/f.zip?x=1":               "f.zip",
		"::bad url::": "download",
	}
	for in, want := range cases {
		if got := FilenameFromURL(in); got != want {
			t.Errorf("FilenameFromURL(%q) = %q, 期望 %q", in, got, want)
		}
	}
}

func TestDownload(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 5000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 下载走的是桶的公开地址，不该带上 daemon 的令牌
		if r.Header.Get("Authorization") != "" {
			t.Error("下载请求不该带 Authorization")
		}
		// 显式声明长度：body 超过 4KB 时 net/http 会改用 chunked，进度就没有分母了
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.Write(body)
	}))
	defer srv.Close()

	cli, _ := New(srv.URL, testToken, 5*time.Second)
	dst := filepath.Join(t.TempDir(), "f.bin")
	var lastTransferred, lastTotal int64
	n, err := cli.Download(context.Background(), srv.URL+"/f.bin", dst, func(transferred, total int64) {
		lastTransferred, lastTotal = transferred, total
	})
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if n != int64(len(body)) || lastTransferred != int64(len(body)) || lastTotal != int64(len(body)) {
		t.Errorf("字节数不对: n=%d 进度=%d/%d", n, lastTransferred, lastTotal)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("落地文件内容不对: err=%v len=%d", err, len(got))
	}
	// 临时文件要收拾干净
	if _, err := os.Stat(dst + partSuffix); err == nil {
		t.Error("下载完不该留下 .part 文件")
	}
}

// 桶没给 Content-Length（chunked）时也要能下完，只是进度没有分母。
func TestDownloadUnknownLength(t *testing.T) {
	body := bytes.Repeat([]byte("y"), 5000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(body)
	}))
	defer srv.Close()

	cli, _ := New(srv.URL, testToken, 5*time.Second)
	dst := filepath.Join(t.TempDir(), "f.bin")
	var lastTotal int64
	n, err := cli.Download(context.Background(), srv.URL+"/f.bin", dst, func(_, total int64) { lastTotal = total })
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if n != int64(len(body)) {
		t.Errorf("字节数 = %d, 期望 %d", n, len(body))
	}
	if lastTotal > 0 {
		t.Errorf("长度未知时 total 应为负或 0, 得到 %d", lastTotal)
	}
}

func TestDownloadNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	cli, _ := New(srv.URL, testToken, time.Second)
	dst := filepath.Join(t.TempDir(), "f.bin")
	if _, err := cli.Download(context.Background(), srv.URL+"/f.bin", dst, nil); err == nil {
		t.Fatal("非 200 应报错")
	} else if !strings.Contains(err.Error(), "403") {
		t.Errorf("错误里应带上状态码: %v", err)
	}
	if _, err := os.Stat(dst); err == nil {
		t.Error("失败时不该留下目标文件")
	}
}

func TestDownloadTruncated(t *testing.T) {
	// 声明 100 字节却只发 10 字节：必须报错，不能交出一个坏文件
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write(bytes.Repeat([]byte("x"), 10))
	}))
	defer srv.Close()

	cli, _ := New(srv.URL, testToken, time.Second)
	dst := filepath.Join(t.TempDir(), "f.bin")
	if _, err := cli.Download(context.Background(), srv.URL+"/f.bin", dst, nil); err == nil {
		t.Fatal("传输被截断时应报错")
	}
	for _, p := range []string{dst, dst + partSuffix} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("失败时不该留下 %s", p)
		}
	}
}
