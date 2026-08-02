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

func TestGuessContentType(t *testing.T) {
	if got := guessContentType("files/t1/a.unknownext"); got != "application/octet-stream" {
		t.Errorf("未知扩展名应回退为 octet-stream, 得到 %q", got)
	}
	if got := guessContentType("files/t1/a.json"); got == "" {
		t.Error(".json 应能推断出类型")
	}
}
