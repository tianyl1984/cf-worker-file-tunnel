// Package notify 在任务结束时提醒用户。
//
// 搬大文件动辄几分钟到几十分钟，人早就切到别的窗口去了，所以完成时要主动喊一声。
// 实现上只调系统自带的命令（mac 的 osascript、Linux 的 notify-send），
// 弹不出来就退化成终端响铃，绝不因为提醒失败影响主流程。
package notify

import (
	"context"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// 提醒方式，取值与配置里的 notify 字段一一对应。
const (
	ModeAuto    = "auto"
	ModeDesktop = "desktop"
	ModeBell    = "bell"
	ModeOff     = "off"
)

// commandTimeout 弹通知的命令必须很快返回，卡住就放弃，别拖着主流程。
const commandTimeout = 5 * time.Second

// Notifier 按配置的方式发提醒。零值可用（等同于 auto，输出丢弃）。
type Notifier struct {
	// Mode 见 Mode* 常量。
	Mode string
	// Out 响铃写到哪，一般是 os.Stderr。为 nil 时响铃静默跳过。
	Out io.Writer
}

// Notify 发一条提醒。title 是标题，body 是正文。
// 提醒本身失败不是错误——它只是锦上添花，所以不返回 error。
func (n *Notifier) Notify(title, body string) {
	switch n.Mode {
	case ModeOff:
		return
	case ModeBell:
		n.bell()
	case ModeDesktop:
		desktop(title, body)
	default: // auto
		if !desktop(title, body) {
			n.bell()
		}
	}
}

// bell 响一声终端铃。终端没开提示音的话它是静默的，所以只当兜底。
func (n *Notifier) bell() {
	if n.Out == nil {
		return
	}
	_, _ = io.WriteString(n.Out, "\a")
}

// desktop 弹系统通知，返回是否弹成功。
func desktop(title, body string) bool {
	name, args := desktopCommand(title, body)
	if name == "" {
		return false
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	return exec.CommandContext(ctx, path, args...).Run() == nil
}

// desktopCommand 给出当前系统弹通知的命令。不支持的系统返回空串。
func desktopCommand(title, body string) (string, []string) {
	switch runtime.GOOS {
	case "darwin":
		// osascript 的参数是一段 AppleScript 源码，字符串得自己转义
		script := "display notification " + appleScriptString(body) + " with title " + appleScriptString(title)
		return "osascript", []string{"-e", script}
	case "linux":
		// notify-send 是 libnotify 的命令，桌面环境一般都带；服务器上没有，走响铃兜底
		return "notify-send", []string{title, body}
	default:
		return "", nil
	}
}

// appleScriptString 把字符串包成 AppleScript 字面量。
// AppleScript 里只有反斜杠和双引号需要转义，换行按 \n 原样传即可。
func appleScriptString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}
