package uploader

import (
	"strings"
	"testing"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-uploader/internal/config"
)

func newTestUploader(cfg config.R2Config) *Uploader {
	return &Uploader{cfg: cfg}
}

func TestBuildKey(t *testing.T) {
	cases := []struct {
		name     string
		prefix   string
		filename string
		want     string
	}{
		{"常规", "files", "movie.mp4", "files/movie.mp4"},
		{"前缀带斜杠", "/files/", "a.zip", "files/a.zip"},
		{"无前缀", "", "a.zip", "a.zip"},
		{"带路径的文件名只取末段", "files", "dir/sub/a.zip", "files/a.zip"},
		{"windows 路径", "files", `C:\tmp\a.zip`, "files/a.zip"},
		{"空文件名兜底", "files", "  ", "files/file"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := newTestUploader(config.R2Config{KeyPrefix: c.prefix})
			if got := u.BuildKey(c.filename); got != c.want {
				t.Errorf("BuildKey(%q) = %q, 期望 %q", c.filename, got, c.want)
			}
		})
	}
}

func TestPublicURL(t *testing.T) {
	u := newTestUploader(config.R2Config{PublicBaseURL: "https://files.example.com"})
	if got, want := u.PublicURL("files/a b.zip"), "https://files.example.com/files/a%20b.zip"; got != want {
		t.Errorf("PublicURL = %q, 期望 %q", got, want)
	}
	// 斜杠是对象键的层级分隔，不能被转义掉
	if got := u.PublicURL("files/中文/名.tar"); !strings.HasPrefix(got, "https://files.example.com/files/") {
		t.Errorf("PublicURL = %q, 层级被破坏了", got)
	}
}

func TestContentDisposition(t *testing.T) {
	got := contentDisposition("中文 名.tar")
	if !strings.HasPrefix(got, "attachment; ") {
		t.Errorf("缺少 attachment: %q", got)
	}
	// 非 ASCII 字符在 filename= 里要退化成下划线，真实文件名走 filename*
	if !strings.Contains(got, `filename="__ _.tar"`) {
		t.Errorf("ASCII 兜底不对: %q", got)
	}
	if !strings.Contains(got, "filename*=UTF-8''") {
		t.Errorf("缺少 RFC 5987 文件名: %q", got)
	}
}

func TestGuessContentType(t *testing.T) {
	if got := guessContentType("a/b.json"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("json 推断为 %q", got)
	}
	if got := guessContentType("a/b.unknown-ext"); got != "application/octet-stream" {
		t.Errorf("未知扩展名应该兜底成 octet-stream，实际 %q", got)
	}
}
