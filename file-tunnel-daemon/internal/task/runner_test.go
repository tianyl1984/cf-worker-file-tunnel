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
		// docker 任务从镜像引用推导，而不是 URL
		{&protocol.Task{Type: protocol.TypeTaskDocker, Image: "nginx:1.27"}, "nginx_1.27.tar"},
		{&protocol.Task{Type: protocol.TypeTaskDocker, Image: "ghcr.io/org/app"}, "app_latest.tar"},
		{&protocol.Task{Type: protocol.TypeTaskDocker, Image: "nginx", Filename: "my.tar"}, "my.tar"},
	}
	for _, c := range cases {
		if got := filenameOf(c.task); got != c.want {
			t.Errorf("filenameOf(%+v) = %q, 期望 %q", c.task, got, c.want)
		}
	}
}

func TestRunnerValidate(t *testing.T) {
	// dk 为 nil 表示本实例没启用 docker
	noDocker := &Runner{}
	if err := noDocker.validate(&protocol.Task{Type: protocol.TypeTaskDocker, Image: "nginx"}); err == nil {
		t.Error("未启用 docker 时应拒绝镜像任务")
	}
	if err := noDocker.validate(&protocol.Task{URL: "https://a.com/f.zip"}); err != nil {
		t.Errorf("url 任务应通过, 得到 %v", err)
	}
	if err := noDocker.validate(&protocol.Task{Type: "whatever"}); err == nil {
		t.Error("未知任务类型应被拒绝")
	}
}
