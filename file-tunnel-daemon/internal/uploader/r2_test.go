package uploader

import (
	"testing"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/config"
)

func TestBuildKey(t *testing.T) {
	cases := []struct {
		name     string
		prefix   string
		taskID   string
		filename string
		want     string
	}{
		{"常规", "files", "t1", "movie.mp4", "files/t1/movie.mp4"},
		{"前缀带斜杠", "/files/", "t1", "a.zip", "files/t1/a.zip"},
		{"空前缀", "", "t1", "a.zip", "t1/a.zip"},
		{"文件名含路径", "files", "t1", "../../etc/passwd", "files/t1/passwd"},
		{"windows 路径", "files", "t1", `C:\tmp\x.iso`, "files/t1/x.iso"},
		{"空文件名", "files", "t1", "", "files/t1/file"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := &Uploader{cfg: config.R2Config{KeyPrefix: c.prefix}}
			if got := u.BuildKey(c.taskID, c.filename); got != c.want {
				t.Errorf("BuildKey(%q, %q) = %q, 期望 %q", c.taskID, c.filename, got, c.want)
			}
		})
	}
}

func TestPublicURL(t *testing.T) {
	cases := []struct {
		name string
		base string
		key  string
		want string
	}{
		{"常规", "https://files.example.com", "files/t1/a.zip", "https://files.example.com/files/t1/a.zip"},
		{"中文文件名", "https://files.example.com", "files/t1/中文.mp4", "https://files.example.com/files/t1/%E4%B8%AD%E6%96%87.mp4"},
		{"空格与井号", "https://files.example.com", "files/t1/a b#c.zip", "https://files.example.com/files/t1/a%20b%23c.zip"},
		{"带路径的前缀", "https://cdn.example.com/dl", "t1/a.zip", "https://cdn.example.com/dl/t1/a.zip"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := &Uploader{cfg: config.R2Config{PublicBaseURL: c.base}}
			if got := u.PublicURL(c.key); got != c.want {
				t.Errorf("PublicURL(%q) = %q, 期望 %q", c.key, got, c.want)
			}
		})
	}
}

func TestContentDisposition(t *testing.T) {
	cases := []struct {
		name     string
		filename string
		want     string
	}{
		{
			"ASCII",
			"a.zip",
			`attachment; filename="a.zip"; filename*=UTF-8''a.zip`,
		},
		{
			// 非 ASCII 在 filename 里降级成下划线，filename* 保留原名
			"中文",
			"中文 报告.pdf",
			`attachment; filename="__ __.pdf"; filename*=UTF-8''%E4%B8%AD%E6%96%87%20%E6%8A%A5%E5%91%8A.pdf`,
		},
		{
			// 引号会把 filename="..." 截断，必须替换掉
			"含引号",
			`a"b.zip`,
			`attachment; filename="a_b.zip"; filename*=UTF-8''a%22b.zip`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := contentDisposition(c.filename); got != c.want {
				t.Errorf("contentDisposition(%q) = %q, 期望 %q", c.filename, got, c.want)
			}
		})
	}
}

func TestGuessContentType(t *testing.T) {
	if got := guessContentType("files/t1/a.unknownext"); got != "application/octet-stream" {
		t.Errorf("未知扩展名应回退为 octet-stream, 得到 %q", got)
	}
	if got := guessContentType("files/t1/a.json"); got == "" {
		t.Error(".json 应能推断出类型")
	}
}
