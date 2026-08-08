package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-client/internal/client"
)

var statusText = map[string]string{
	client.StatusQueued:   "排队中",
	client.StatusRunning:  "传输中",
	client.StatusSuccess:  "已完成",
	client.StatusFailed:   "失败",
	client.StatusCanceled: "已取消",
}

var stageText = map[string]string{
	client.StageDownload: "下载中",
	client.StageUpload:   "上传中",
	client.StagePull:     "拉取镜像",
	client.StageSave:     "导出镜像",
}

func statusOf(state *client.TaskState) string {
	if s, ok := statusText[state.Status]; ok {
		return s
	}
	return state.Status
}

func stageOf(state *client.TaskState) string {
	if s, ok := stageText[state.Stage]; ok {
		return s
	}
	return state.Stage
}

// progressText 是一行进度描述，例如「上传中 45.2% 9.0 MB/20.0 MB」。
// 总量未知时退化成已传字节数加上 daemon 给的说明（例如「已拉取 3/7 层」）。
func progressText(state *client.TaskState) string {
	if state.Status != client.StatusRunning {
		return statusOf(state)
	}
	parts := []string{stageOf(state)}
	switch {
	case state.Total > 0:
		parts = append(parts, fmt.Sprintf("%.1f%%", float64(state.Transferred)*100/float64(state.Total)),
			formatBytes(state.Transferred)+"/"+formatBytes(state.Total))
	case state.Transferred > 0:
		parts = append(parts, formatBytes(state.Transferred))
	}
	if state.Detail != "" {
		parts = append(parts, state.Detail)
	}
	return strings.Join(parts, "  ")
}

// formatBytes 按 1024 进制转成人能读的大小。
func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 3; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGT"[exp])
}

// formatElapsed 把毫秒数转成「1m31s」这样的耗时。
func formatElapsed(ms int64) string {
	if ms <= 0 {
		return "-"
	}
	d := time.Duration(ms) * time.Millisecond
	if d < time.Second {
		return d.String()
	}
	return d.Round(time.Second).String()
}

func formatTime(unixMS int64) string {
	if unixMS <= 0 {
		return "-"
	}
	return time.UnixMilli(unixMS).Format("2006-01-02 15:04:05")
}

// runeWidth 是一个字符占几格。中日韩字符和全角标点占两格，其余算一格。
// 这个判断粗糙但够用——要精确得引 golang.org/x/text，而本模块不引第三方库。
func runeWidth(r rune) int {
	if r > 0x2E80 {
		return 2
	}
	return 1
}

// dispWidth 是字符串的显示宽度。
// 标准库的 tabwriter 按字节算宽度，中文一个字算三格，表格会歪，所以自己算。
func dispWidth(s string) int {
	w := 0
	for _, r := range s {
		w += runeWidth(r)
	}
	return w
}

// truncate 按显示宽度截断。给列表输出用。
func truncate(s string, width int) string {
	if width <= 0 {
		return s
	}
	w := 0
	for i, r := range s {
		if w+runeWidth(r) > width {
			return s[:i] + "..."
		}
		w += runeWidth(r)
	}
	return s
}

// printTable 按显示宽度对齐地打一张表。列间隔两格，最后一列不补空格。
func printTable(w io.Writer, rows [][]string) {
	if len(rows) == 0 {
		return
	}
	widths := make([]int, len(rows[0]))
	for _, row := range rows {
		for i, cell := range row {
			if i < len(widths) && dispWidth(cell) > widths[i] {
				widths[i] = dispWidth(cell)
			}
		}
	}
	for _, row := range rows {
		var b strings.Builder
		for i, cell := range row {
			b.WriteString(cell)
			if i < len(row)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-dispWidth(cell)+2))
			}
		}
		fmt.Fprintln(w, b.String())
	}
}

// isTTY 判断输出是不是终端。是终端才用 \r 原地刷进度，
// 重定向到文件或管道时改成逐行打，免得输出里全是控制字符。
func isTTY(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
