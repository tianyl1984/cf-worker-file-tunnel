package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-client/internal/client"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-client/internal/config"
)

// submitOptions 是提交命令的选项。
type submitOptions struct {
	options
	taskID     string
	filename   string
	maxBytes   int64
	noWait     bool
	output     string
	noDownload bool
	force      bool
}

func (o *submitOptions) bind(fs *flag.FlagSet) {
	o.options.bind(fs)
	fs.StringVar(&o.taskID, "id", "", "自己指定任务 ID（同 ID 重复提交只会跑一次，可用来做重试幂等）")
	fs.StringVar(&o.filename, "name", "", "指定文件名（默认由 daemon 推断）")
	fs.Int64Var(&o.maxBytes, "max-bytes", 0, "单文件大小上限（字节），0 表示用 daemon 的默认配置")
	fs.BoolVar(&o.noWait, "no-wait", false, "提交完就返回，不等任务结束（也就不会下载到本地）")
	fs.StringVar(&o.output, "o", "", "存到哪：文件路径或目录，默认存到当前目录")
	fs.BoolVar(&o.noDownload, "no-download", false, "搬完就结束，不下载到本地，只给出下载地址")
	fs.BoolVar(&o.force, "force", false, "本地已有同名文件时覆盖")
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

// taskTypeOf 按目标推断任务类型：http/https 开头的是要下载的地址，其余一律当 docker 镜像。
// 镜像引用（nginx:1.27、ghcr.io/org/app:v1）本来就不带协议，所以这条规则不会误判。
func taskTypeOf(target string) string {
	lower := strings.ToLower(strings.TrimSpace(target))
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return "url"
	}
	return "docker"
}

func cmdGet(ctx context.Context, args []string) error {
	fs := newFlagSet("get", "<地址或镜像> [选项]")
	var opts submitOptions
	opts.bind(fs)
	headers := headerFlag{}
	fs.Var(headers, "header", "附加请求头，形如 Referer=https://a.com，可重复（只对下载地址有效）")
	platform := fs.String("platform", "", "镜像架构，例如 linux/amd64（只对镜像有效，默认跟随 daemon 所在机器）")
	operands, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(operands) != 1 {
		fs.Usage()
		return errors.New("需要且只需要一个目标：http/https 开头的地址，或一个 docker 镜像引用")
	}

	target := strings.TrimSpace(operands[0])
	task := &client.Task{
		TaskID:   opts.taskID,
		Type:     taskTypeOf(target),
		Filename: opts.filename,
		MaxBytes: opts.maxBytes,
	}
	if task.Type == "url" {
		task.URL = target
		if len(headers) > 0 {
			task.Headers = headers
		}
	} else {
		task.Image = target
		task.Platform = *platform
	}
	return submit(ctx, &opts, task)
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

	// 说明性的话一律走 stderr，stdout 只留一个能直接用的值，方便 X=$(ftc get ...) 这么用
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

	state, err = follow(ctx, cli, cfg, state.TaskID, opts.jsonOut)
	if err != nil {
		return err
	}
	if !opts.jsonOut {
		printResult(state)
	}
	if state.Status != client.StatusSuccess {
		notifier(cfg).Notify("文件搬运通道", notifyBody(state, ""))
		if opts.jsonOut {
			_ = printJSON(state)
		}
		return errTaskFailed
	}

	// 搬到桶里只是半程，默认接着拉到本地——大多数时候人要的就是这个文件
	localPath := ""
	if !opts.noDownload {
		if localPath, err = downloadLocal(ctx, cli, state, opts); err != nil {
			notifier(cfg).Notify("文件搬运通道", "下载到本地失败："+truncate(err.Error(), 120))
			return err
		}
	}
	notifier(cfg).Notify("文件搬运通道", notifyBody(state, localPath))

	if opts.jsonOut {
		return printJSON(struct {
			*client.TaskState
			LocalPath string `json:"local_path,omitempty"`
		}{state, localPath})
	}
	// 下到本地了就报路径（下一步多半是去用这个文件），没下就报地址
	if localPath != "" {
		fmt.Println(localPath)
	} else {
		fmt.Println(state.URL)
	}
	return nil
}

// downloadLocal 把搬好的文件从桶里拉到本地，返回落地路径。
func downloadLocal(ctx context.Context, cli *client.Client, state *client.TaskState, opts *submitOptions) (string, error) {
	dst, err := localPathFor(state.URL, opts.output)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(dst); err == nil && !opts.force {
		return "", fmt.Errorf("本地已有 %s（要覆盖加 -force，或用 -o 换个位置）", dst)
	}

	p := newProgressPrinter(opts.jsonOut)
	throttle := newThrottler(200 * time.Millisecond)
	written, err := cli.Download(ctx, state.URL, dst, func(transferred, total int64) {
		if throttle.allow() {
			p.line(downloadText(transferred, total))
		}
	})
	p.clear()
	if err != nil {
		return "", err
	}
	if !opts.jsonOut {
		fmt.Fprintf(os.Stderr, "✔ 已下载到本地  %s  %s\n", dst, formatBytes(written))
	}
	return dst, nil
}

// localPathFor 定下文件存到哪：-o 可以是文件路径，也可以是目录（末尾带分隔符或已存在的目录）。
func localPathFor(rawURL, output string) (string, error) {
	name := client.FilenameFromURL(rawURL)
	if output == "" {
		return name, nil
	}
	isDir := strings.HasSuffix(output, string(filepath.Separator))
	if info, err := os.Stat(output); err == nil && info.IsDir() {
		isDir = true
	}
	if !isDir {
		if dir := filepath.Dir(output); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return "", fmt.Errorf("创建目录 %s: %w", dir, err)
			}
		}
		return output, nil
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		return "", fmt.Errorf("创建目录 %s: %w", output, err)
	}
	return filepath.Join(output, name), nil
}

func downloadText(transferred, total int64) string {
	if total > 0 {
		return fmt.Sprintf("下载到本地  %.1f%%  %s/%s",
			float64(transferred)*100/float64(total), formatBytes(transferred), formatBytes(total))
	}
	return "下载到本地  " + formatBytes(transferred)
}

// follow 盯着任务直到终态，进度打在 stderr。提醒和结果输出由调用方决定——
// get 要等本地下载也完成了再提醒，status 则在任务结束时就提醒。
func follow(ctx context.Context, cli *client.Client, cfg *config.Config, taskID string, jsonOut bool) (*client.TaskState, error) {
	p := newProgressPrinter(jsonOut)
	state, err := cli.Wait(ctx, taskID, cfg.PollInterval.Std(), p.update)
	p.clear()
	if err != nil {
		return nil, explain(err, cfg)
	}
	return state, nil
}

// notifyBody 是提醒的正文。localPath 非空表示文件已经落到本地了。
func notifyBody(state *client.TaskState, localPath string) string {
	switch state.Status {
	case client.StatusSuccess:
		if localPath != "" {
			return fmt.Sprintf("已下载到本地：%s（%s）", localPath, formatBytes(state.Size))
		}
		return fmt.Sprintf("已完成：%s（%s，耗时 %s）",
			truncate(state.Source, 60), formatBytes(state.Size), formatElapsed(state.ElapsedMS))
	case client.StatusCanceled:
		return "已取消：" + truncate(state.Source, 60)
	default:
		return fmt.Sprintf("失败：%s\n%s", truncate(state.Source, 60), truncate(state.Error, 120))
	}
}

// printResult 打任务终态，全部走 stderr——stdout 留给最后那一个可直接使用的值。
func printResult(state *client.TaskState) {
	switch state.Status {
	case client.StatusSuccess:
		fmt.Fprintf(os.Stderr, "✔ 已搬到桶里  大小 %s  耗时 %s\n", formatBytes(state.Size), formatElapsed(state.ElapsedMS))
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
	if state.Done() {
		return
	}
	p.line(progressText(state))
}

// line 打一行进度。内容没变就不重复打。
func (p *progressPrinter) line(line string) {
	if p.silent || line == p.last {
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
	p.width, p.last = 0, ""
}

// throttler 限制刷新频率。下载的进度回调是每读一块就来一次，不节流会把终端刷爆。
type throttler struct {
	interval time.Duration
	last     time.Time
}

func newThrottler(interval time.Duration) *throttler {
	return &throttler{interval: interval}
}

func (t *throttler) allow() bool {
	now := time.Now()
	if now.Sub(t.last) < t.interval {
		return false
	}
	t.last = now
	return true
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

	var state *client.TaskState
	if *wait {
		// status -wait 只盯任务，不下载到本地——要文件就用 ftc get
		if state, err = follow(ctx, cli, cfg, operands[0], opts.jsonOut); err != nil {
			return err
		}
		notifier(cfg).Notify("文件搬运通道", notifyBody(state, ""))
	} else if state, err = cli.Get(ctx, operands[0]); err != nil {
		return explain(err, cfg)
	}

	if opts.jsonOut {
		if err := printJSON(state); err != nil {
			return err
		}
		if state.Status != client.StatusSuccess && state.Done() {
			return errTaskFailed
		}
		return nil
	}
	// status 是给人看的详情（下载地址就在表里），要拿单个值用 -json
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
