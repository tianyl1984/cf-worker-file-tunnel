package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-client/internal/client"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-client/internal/config"
)

// submitOptions 是两个提交命令共用的选项。
type submitOptions struct {
	options
	taskID   string
	filename string
	maxBytes int64
	noWait   bool
}

func (o *submitOptions) bind(fs *flag.FlagSet) {
	o.options.bind(fs)
	fs.StringVar(&o.taskID, "id", "", "自己指定任务 ID（同 ID 重复提交只会跑一次，可用来做重试幂等）")
	fs.StringVar(&o.filename, "name", "", "指定文件名（默认由 daemon 推断）")
	fs.Int64Var(&o.maxBytes, "max-bytes", 0, "单文件大小上限（字节），0 表示用 daemon 的默认配置")
	fs.BoolVar(&o.noWait, "no-wait", false, "提交完就返回，不等任务结束")
}

// headerFlag 收集可重复的 -header k=v。
type headerFlag map[string]string

func (h headerFlag) String() string { return "" }

func (h headerFlag) Set(v string) error {
	name, value, ok := strings.Cut(v, "=")
	if !ok || strings.TrimSpace(name) == "" {
		return fmt.Errorf("请求头要写成 名字=值 的形式，当前是 %q", v)
	}
	h[strings.TrimSpace(name)] = value
	return nil
}

func cmdGet(ctx context.Context, args []string) error {
	fs := newFlagSet("get", "<地址> [选项]")
	var opts submitOptions
	opts.bind(fs)
	headers := headerFlag{}
	fs.Var(headers, "header", "附加请求头，形如 Referer=https://a.com，可重复")
	operands, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(operands) != 1 {
		fs.Usage()
		return errors.New("需要且只需要一个源地址")
	}

	task := &client.Task{
		TaskID:   opts.taskID,
		Type:     "url",
		URL:      operands[0],
		Filename: opts.filename,
		MaxBytes: opts.maxBytes,
	}
	if len(headers) > 0 {
		task.Headers = headers
	}
	return submit(ctx, &opts, task)
}

func cmdDocker(ctx context.Context, args []string) error {
	fs := newFlagSet("docker", "<镜像> [选项]")
	var opts submitOptions
	opts.bind(fs)
	platform := fs.String("platform", "", "镜像架构，例如 linux/amd64（默认跟随 daemon 所在机器）")
	operands, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(operands) != 1 {
		fs.Usage()
		return errors.New("需要且只需要一个镜像引用，例如 nginx:1.27")
	}

	return submit(ctx, &opts, &client.Task{
		TaskID:   opts.taskID,
		Type:     "docker",
		Image:    operands[0],
		Platform: *platform,
		Filename: opts.filename,
		MaxBytes: opts.maxBytes,
	})
}

// submit 提交任务，默认盯到结束。
func submit(ctx context.Context, opts *submitOptions, task *client.Task) error {
	cli, cfg, err := opts.setup()
	if err != nil {
		return err
	}

	state, err := cli.Submit(ctx, task)
	if err != nil {
		return explain(err, cfg)
	}

	// 说明性的话一律走 stderr，stdout 只留一个能直接用的值
	//（-no-wait 是任务 ID，等到完成是下载地址），方便 ID=$(ftc get ...) 这么用
	if !opts.jsonOut {
		fmt.Fprintf(os.Stderr, "已提交 %s（%s）\n来源: %s\n", state.TaskID, state.Type, state.Source)
	}
	if opts.noWait {
		if opts.jsonOut {
			return printJSON(state)
		}
		fmt.Fprintf(os.Stderr, "查看: ftc status %s\n", state.TaskID)
		fmt.Println(state.TaskID)
		return nil
	}
	return follow(ctx, cli, cfg, state.TaskID, opts.jsonOut)
}

// follow 盯着任务直到终态：进度打在 stderr（stdout 留给最终结果，方便 `$(...)` 取地址），
// 结束时提醒一声。
func follow(ctx context.Context, cli *client.Client, cfg *config.Config, taskID string, jsonOut bool) error {
	p := newProgressPrinter(jsonOut)
	state, err := cli.Wait(ctx, taskID, cfg.PollInterval.Std(), p.update)
	p.clear()
	if err != nil {
		return explain(err, cfg)
	}

	notifier(cfg).Notify("文件搬运通道", notifyBody(state))
	if jsonOut {
		if err := printJSON(state); err != nil {
			return err
		}
	} else {
		printResult(state)
	}
	if state.Status != client.StatusSuccess {
		return errTaskFailed
	}
	return nil
}

func notifyBody(state *client.TaskState) string {
	switch state.Status {
	case client.StatusSuccess:
		return fmt.Sprintf("已完成：%s（%s，耗时 %s）",
			truncate(state.Source, 60), formatBytes(state.Size), formatElapsed(state.ElapsedMS))
	case client.StatusCanceled:
		return "已取消：" + truncate(state.Source, 60)
	default:
		return fmt.Sprintf("失败：%s\n%s", truncate(state.Source, 60), truncate(state.Error, 120))
	}
}

// printResult 打最终结果。下载地址单独一行打在 stdout，方便直接管道给 curl/wget。
func printResult(state *client.TaskState) {
	switch state.Status {
	case client.StatusSuccess:
		fmt.Fprintf(os.Stderr, "✔ 已完成  大小 %s  耗时 %s\n", formatBytes(state.Size), formatElapsed(state.ElapsedMS))
		fmt.Println(state.URL)
	case client.StatusCanceled:
		fmt.Fprintln(os.Stderr, "已取消")
	default:
		fmt.Fprintf(os.Stderr, "✘ 失败: %s\n", state.Error)
	}
}

// progressPrinter 打进度。终端里用 \r 原地刷，重定向时只在状态变化时打一行。
type progressPrinter struct {
	silent bool
	tty    bool
	width  int
	last   string
}

func newProgressPrinter(silent bool) *progressPrinter {
	return &progressPrinter{silent: silent, tty: isTTY(os.Stderr)}
}

func (p *progressPrinter) update(state *client.TaskState) {
	if p.silent || state.Done() {
		return
	}
	line := progressText(state)
	if line == p.last {
		return
	}
	p.last = line
	if !p.tty {
		fmt.Fprintln(os.Stderr, line)
		return
	}
	// 上一行更长时会留下残字，用空格补齐盖掉
	pad := ""
	if n := p.width - dispWidth(line); n > 0 {
		pad = strings.Repeat(" ", n)
	}
	p.width = dispWidth(line)
	fmt.Fprint(os.Stderr, "\r"+line+pad)
}

// clear 擦掉进度行，给最终结果让位。
func (p *progressPrinter) clear() {
	if p.silent || !p.tty || p.width == 0 {
		return
	}
	fmt.Fprint(os.Stderr, "\r"+strings.Repeat(" ", p.width)+"\r")
}

func cmdStatus(ctx context.Context, args []string) error {
	fs := newFlagSet("status", "<任务ID> [选项]")
	var opts options
	opts.bind(fs)
	wait := fs.Bool("wait", false, "盯着这个任务直到结束")
	operands, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(operands) != 1 {
		fs.Usage()
		return errors.New("需要一个任务 ID")
	}

	cli, cfg, err := opts.setup()
	if err != nil {
		return err
	}
	if *wait {
		return follow(ctx, cli, cfg, operands[0], opts.jsonOut)
	}

	state, err := cli.Get(ctx, operands[0])
	if err != nil {
		return explain(err, cfg)
	}
	if opts.jsonOut {
		return printJSON(state)
	}
	printDetail(state)
	if state.Status != client.StatusSuccess && state.Done() {
		return errTaskFailed
	}
	return nil
}

func printDetail(state *client.TaskState) {
	var rows [][]string
	row := func(k, v string) {
		if v != "" {
			rows = append(rows, []string{k, v})
		}
	}
	row("任务 ID", state.TaskID)
	row("类型", state.Type)
	row("来源", state.Source)
	row("状态", statusOf(state))
	if state.Status == client.StatusRunning {
		row("进度", progressText(state))
	}
	row("大小", sizeText(state))
	row("耗时", formatElapsed(state.ElapsedMS))
	row("提交于", formatTime(state.CreatedAt))
	row("更新于", formatTime(state.UpdatedAt))
	row("对象键", state.Key)
	row("下载地址", state.URL)
	row("错误", state.Error)
	printTable(os.Stdout, rows)
}

func sizeText(state *client.TaskState) string {
	if state.Size > 0 {
		return formatBytes(state.Size)
	}
	return ""
}

// listProgress 是列表里那一格：跑着的看进度，跑完的看大小，
// 状态列已经写了「失败/已取消」，这里就别再重复一遍。
func listProgress(state *client.TaskState) string {
	if state.Status == client.StatusRunning {
		return progressText(state)
	}
	if s := sizeText(state); s != "" {
		return s
	}
	return "-"
}

func cmdList(ctx context.Context, args []string) error {
	fs := newFlagSet("list", "[选项]")
	var opts options
	opts.bind(fs)
	active := fs.Bool("active", false, "只列还没结束的任务")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cli, cfg, err := opts.setup()
	if err != nil {
		return err
	}
	list, err := cli.List(ctx)
	if err != nil {
		return explain(err, cfg)
	}
	if *active {
		kept := list[:0]
		for _, s := range list {
			if !s.Done() {
				kept = append(kept, s)
			}
		}
		list = kept
	}
	if opts.jsonOut {
		return printJSON(map[string]any{"list": list})
	}
	if len(list) == 0 {
		fmt.Println("没有任务")
		return nil
	}

	rows := [][]string{{"任务 ID", "状态", "进度/大小", "提交于", "来源"}}
	for i := range list {
		s := &list[i]
		rows = append(rows, []string{
			s.TaskID, statusOf(s), listProgress(s), formatTime(s.CreatedAt), truncate(s.Source, 50),
		})
	}
	printTable(os.Stdout, rows)
	return nil
}

func cmdCancel(ctx context.Context, args []string) error {
	fs := newFlagSet("cancel", "<任务ID> [选项]")
	var opts options
	opts.bind(fs)
	operands, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(operands) != 1 {
		fs.Usage()
		return errors.New("需要一个任务 ID")
	}

	cli, cfg, err := opts.setup()
	if err != nil {
		return err
	}
	state, err := cli.Cancel(ctx, operands[0])
	if err != nil {
		return explain(err, cfg)
	}
	if opts.jsonOut {
		return printJSON(state)
	}
	fmt.Printf("已请求取消 %s，当前状态 %s\n", state.TaskID, statusOf(state))
	return nil
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
