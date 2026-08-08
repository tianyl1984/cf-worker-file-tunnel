// Command ftc 是 file-tunnel 的命令行客户端：把搬运任务提交给 daemon 的直连接口，
// 盯着进度，搬完了提醒一声并给出下载地址。
//
// 它只跟 daemon 说话，不经过 cloudflare worker，因此提交的任务在网页端看不到。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-client/internal/client"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-client/internal/config"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-client/internal/notify"
)

// version 由构建时通过 -ldflags "-X main.version=..." 注入。
var version = "dev"

const usage = `ftc —— file-tunnel 命令行客户端

用法:
  ftc get <地址或镜像> [选项]  搬运一个文件/镜像，搬完直接下载到本地
  ftc status <任务ID>          查看任务状态
  ftc list                     列出 daemon 上还留着的任务
  ftc cancel <任务ID>          取消一个在途任务
  ftc config                   显示当前生效的配置并探活
  ftc init [路径]              生成配置模板
  ftc version                  打印版本

目标是 http/https 开头的就下载文件，其余一律当 docker 镜像拉取并导出成 tar：
  ftc get https://example.com/movie.mp4
  ftc get nginx:1.27

get 默认会一路做到底：提交 -> 盯进度 -> 从桶里把文件拉到当前目录 -> 提醒一声。
只要地址不要文件就加 -no-download，换个落地位置用 -o。

常用选项（各子命令的 -h 里有全部）:
  -config PATH   指定配置文件
  -o PATH        文件存到哪，可以是文件路径或目录
  -no-download   不下载到本地，只给出下载地址
  -no-wait       提交完就返回，不等任务结束
  -json          以 JSON 输出，便于脚本处理

配置文件按「-config -> FTC_CONFIG -> 当前目录 -> ftc 所在目录 -> 用户配置目录」的顺序查找
（文件名 file-tunnel-client.json，ftc 旁边也认 config.json），ftc config 能看到找过哪些地方。
server / token 也可以用 FTC_SERVER / FTC_TOKEN 环境变量覆盖。

退出码: 0 成功；1 客户端或调用出错；2 任务本身失败或被取消。`

// errTaskFailed 表示调用一切正常，只是任务本身没搬成功，用它区分退出码。
var errTaskFailed = errors.New("任务未成功")

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(1)
	}

	// Ctrl-C 只结束本地等待，不会取消 daemon 上的任务（要取消得显式 ftc cancel）
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	err := run(ctx, os.Args[1], os.Args[2:])
	switch {
	case err == nil:
		return
	case errors.Is(err, errTaskFailed):
		os.Exit(2)
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(os.Stderr, "\n已中断（任务还在 daemon 上跑，用 ftc status 查，或 ftc cancel 取消）")
		os.Exit(1)
	default:
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cmd string, args []string) error {
	switch cmd {
	case "get":
		return cmdGet(ctx, args)
	case "status":
		return cmdStatus(ctx, args)
	case "list":
		return cmdList(ctx, args)
	case "cancel":
		return cmdCancel(ctx, args)
	case "config":
		return cmdConfig(ctx, args)
	case "init":
		return cmdInit(args)
	case "version", "-v", "--version":
		fmt.Println(version)
		return nil
	case "help", "-h", "--help":
		fmt.Println(usage)
		return nil
	default:
		return fmt.Errorf("未知命令 %q，用 ftc help 看用法", cmd)
	}
}

// options 是所有子命令共用的选项。
type options struct {
	configPath string
	jsonOut    bool
}

func (o *options) bind(fs *flag.FlagSet) {
	fs.StringVar(&o.configPath, "config", "", "配置文件路径（默认自动查找）")
	fs.BoolVar(&o.jsonOut, "json", false, "以 JSON 输出")
}

// setup 加载配置并建好客户端。所有子命令的第一步都是它。
func (o *options) setup() (*client.Client, *config.Config, error) {
	cfg, err := config.Load(o.configPath)
	if err != nil {
		return nil, nil, fmt.Errorf("%w\n提示: 用 ftc init 生成配置模板", err)
	}
	cli, err := client.New(cfg.Server, cfg.Token, cfg.Timeout.Std())
	if err != nil {
		return nil, nil, err
	}
	return cli, cfg, nil
}

// notifier 按配置构造提醒器。提醒写到 stderr，不污染 -json 的输出。
func notifier(cfg *config.Config) *notify.Notifier {
	return &notify.Notifier{Mode: cfg.Notify, Out: os.Stderr}
}

// newFlagSet 造一个带统一用法说明的 FlagSet。
func newFlagSet(name, args string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "用法: ftc %s %s\n\n选项:\n", name, args)
		fs.PrintDefaults()
	}
	return fs
}

// parseArgs 解析子命令参数，返回位置参数。
//
// 标准库的 flag 碰到第一个非选项参数就停止解析，于是 `ftc get <地址> -no-wait`
// 会把 -no-wait 当成普通参数——而这恰恰是最自然的写法。这里循环解析，
// 每轮挑掉一个位置参数再继续，选项写在地址前面还是后面都认。
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var operands []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return operands, nil
		}
		operands = append(operands, rest[0])
		args = rest[1:]
	}
}

// explain 把调用错误翻译成能直接照做的提示。
func explain(err error, cfg *config.Config) error {
	switch {
	case client.Unauthorized(err):
		return fmt.Errorf("%w\n提示: token 不对，它应该与 daemon 的 worker.token（FTD_WORKER_TOKEN）一致", err)
	case client.NotFound(err):
		return fmt.Errorf("%w\n提示: 任务可能已超过保留时长被清理，或 daemon 重启过（状态只在内存里）", err)
	case cfg != nil && errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w\n提示: 连不上 %s，确认 daemon 开了直连模式（http.enabled）且地址端口正确", err, cfg.Server)
	default:
		return err
	}
}
