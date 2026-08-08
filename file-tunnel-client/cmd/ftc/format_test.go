package main

import (
	"strings"
	"testing"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-client/internal/client"
)

func TestFormatBytes(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{1024, "1.0 KB"},
		{1536, "1.5 KB"},
		{20 * 1024 * 1024, "20.0 MB"},
		{3 * 1024 * 1024 * 1024, "3.0 GB"},
		{5 * 1024 * 1024 * 1024 * 1024, "5.0 TB"},
	}
	for _, c := range cases {
		if got := formatBytes(c.in); got != c.want {
			t.Errorf("formatBytes(%d) = %q, 期望 %q", c.in, got, c.want)
		}
	}
}

func TestProgressText(t *testing.T) {
	cases := []struct {
		name  string
		state *client.TaskState
		want  string
	}{
		{"排队中只显示状态", &client.TaskState{Status: client.StatusQueued}, "排队中"},
		{"有总量就报百分比", &client.TaskState{
			Status: client.StatusRunning, Stage: client.StageUpload, Transferred: 512, Total: 1024,
		}, "上传中  50.0%  512 B/1.0 KB"},
		// docker pull 常常拿不到字节数，这时靠 detail 让人看出还在动
		{"没总量就靠 detail", &client.TaskState{
			Status: client.StatusRunning, Stage: client.StagePull, Detail: "已拉取 3/7 层",
		}, "拉取镜像  已拉取 3/7 层"},
		{"没总量但有已传字节", &client.TaskState{
			Status: client.StatusRunning, Stage: client.StageDownload, Transferred: 2048,
		}, "下载中  2.0 KB"},
	}
	for _, c := range cases {
		if got := progressText(c.state); got != c.want {
			t.Errorf("%s: = %q, 期望 %q", c.name, got, c.want)
		}
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("https://a.com/f.zip", 100); got != "https://a.com/f.zip" {
		t.Errorf("没超宽不该截: %q", got)
	}
	if got := truncate("abcdefghij", 5); got != "abcde..." {
		t.Errorf("截断结果 = %q", got)
	}
	// 中文按两格算，5 格只放得下两个字
	if got := truncate("中文中文中文", 5); got != "中文..." {
		t.Errorf("中文截断结果 = %q", got)
	}
}

func TestPrintTableAlignsByDisplayWidth(t *testing.T) {
	// 标准库 tabwriter 按字节算宽度，中文一个字算三格，表格会歪；printTable 按显示宽度算
	var buf strings.Builder
	printTable(&buf, [][]string{
		{"状态", "大小"},
		{"已完成", "2.9 MB"},
		{"失败", "-"},
	})
	want := "状态    大小\n已完成  2.9 MB\n失败    -\n"
	if got := buf.String(); got != want {
		t.Errorf("表格没对齐:\n%s期望:\n%s", got, want)
	}
}

func TestDispWidth(t *testing.T) {
	if got := dispWidth("已完成"); got != 6 {
		t.Errorf("中文按两格算, 得到 %d", got)
	}
	if got := dispWidth("ok"); got != 2 {
		t.Errorf("ASCII 按一格算, 得到 %d", got)
	}
}

func TestFormatElapsed(t *testing.T) {
	cases := map[int64]string{0: "-", 500: "500ms", 1500: "2s", 91234: "1m31s"}
	for in, want := range cases {
		if got := formatElapsed(in); got != want {
			t.Errorf("formatElapsed(%d) = %q, 期望 %q", in, got, want)
		}
	}
}

func TestHeaderFlag(t *testing.T) {
	h := headerFlag{}
	if err := h.Set("Referer=https://a.com/p?x=1"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	// 值里带 = 不能被切断
	if h["Referer"] != "https://a.com/p?x=1" {
		t.Errorf("解析结果: %+v", h)
	}
	if err := h.Set("没有等号"); err == nil {
		t.Error("格式不对应报错")
	}
}

func TestMaskToken(t *testing.T) {
	if got := maskToken(""); got != "（未配置）" {
		t.Errorf("空 token = %q", got)
	}
	if got := maskToken("short"); got != "***" {
		t.Errorf("短 token 应全遮, 得到 %q", got)
	}
	if got := maskToken("abcdefghijkl"); got != "abc***jkl" {
		t.Errorf("长 token = %q", got)
	}
}
