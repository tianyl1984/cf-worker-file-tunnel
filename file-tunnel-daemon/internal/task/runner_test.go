package task

import (
	"testing"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/protocol"
)

func TestValidateURL(t *testing.T) {
	ok := []string{"https://a.com/f.zip", "http://a.com/f.zip"}
	for _, u := range ok {
		if err := validateURL(u); err != nil {
			t.Errorf("validateURL(%q) 应通过, 得到 %v", u, err)
		}
	}
	bad := []string{"", "file:///etc/passwd", "ftp://a.com/x", "https://", "://x"}
	for _, u := range bad {
		if err := validateURL(u); err == nil {
			t.Errorf("validateURL(%q) 应失败", u)
		}
	}
}

func TestFilenameOf(t *testing.T) {
	cases := []struct {
		task *protocol.Task
		want string
	}{
		{&protocol.Task{Filename: "custom.mp4", URL: "https://a.com/x.zip"}, "custom.mp4"},
		{&protocol.Task{URL: "https://a.com/dir/movie.mp4"}, "movie.mp4"},
		{&protocol.Task{URL: "https://a.com/dir/%E4%B8%AD%E6%96%87.mp4"}, "中文.mp4"},
		{&protocol.Task{URL: "https://a.com/"}, "file"},
		{&protocol.Task{URL: "https://a.com/f.zip?x=1"}, "f.zip"},
	}
	for _, c := range cases {
		if got := filenameOf(c.task); got != c.want {
			t.Errorf("filenameOf(%q) = %q, 期望 %q", c.task.URL, got, c.want)
		}
	}
}
