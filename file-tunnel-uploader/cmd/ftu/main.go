// Command ftu 把一个本地文件上传到 cloudflare R2，并打印出公开下载地址。
//
// 它是 file-tunnel 里最小的那块：不连 worker、不下载源文件、没有任务概念，
// 就是「拿着 daemon 那份配置，把手边的文件传上去」。配置文件格式与 daemon 完全一致，
// 同一份 config.yaml 两边都能用。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-uploader/internal/config"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-uploader/internal/uploader"
)

// version 由构建时通过 -ldflags "-X main.version=..." 注入。
var version = "dev"

const usage = `ftu —— 把本地文件上传到 cloudflare R2

用法:
  ftu -config config.yaml [选项] <本地文件>

配置文件格式与 file-tunnel-daemon 一致（只用其中的 r2 段，其余忽略），
密钥也可以走环境变量，不必写进文件：
  FTU_R2_ACCESS_KEY_ID / FTU_R2_SECRET_ACCESS_KEY（也认 daemon 的 FTD_ 同名变量）

对象键默认是 <r2.key_prefix>/<文件名>，同名文件再传一次会直接覆盖，
要区分就用 -key 自己指定。

上传成功后 stdout 只有一行下载地址（进度和说明都走 stderr），方便脚本取值：
  URL=$(ftu -config config.yaml ./movie.mp4)

选项:`

func main() {
	var (
		configPath  = flag.String("config", "", "配置文件路径（YAML），留空则只用环境变量")
		key         = flag.String("key", "", "R2 对象键，默认 <key_prefix>/<文件名>")
		name        = flag.String("name", "", "下载时保存的文件名，默认取本地文件名")
		contentType = flag.String("content-type", "", "Content-Type，默认按扩展名推断")
		quiet       = flag.Bool("quiet", false, "不打印进度")
		showVersion = flag.Bool("version", false, "打印版本后退出")
	)
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, usage)
		flag.PrintDefaults()
	}
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}

	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(1)
	}

	opts := options{
		configPath:  *configPath,
		localPath:   flag.Arg(0),
		key:         *key,
		name:        *name,
		contentType: *contentType,
		quiet:       *quiet,
	}

	// Ctrl-C 取消在途上传：分片上传会中断，R2 侧的残片交给桶的生命周期规则清理
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, opts); err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "\n已中断")
		} else {
			fmt.Fprintln(os.Stderr, "错误:", err)
		}
		os.Exit(1)
	}
}

// options 是命令行参数整理后的结果。
type options struct {
	configPath  string
	localPath   string
	key         string
	name        string
	contentType string
	quiet       bool
}

func run(ctx context.Context, opts options) error {
	cfg, err := config.Load(opts.configPath)
	if err != nil {
		return err
	}

	info, err := os.Stat(opts.localPath)
	if err != nil {
		return fmt.Errorf("读取本地文件: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("%s 是目录，只能上传单个文件", opts.localPath)
	}

	up, err := uploader.New(ctx, cfg.R2)
	if err != nil {
		return err
	}

	filename := opts.name
	if filename == "" {
		filename = filepath.Base(opts.localPath)
	}
	key := opts.key
	if key == "" {
		key = up.BuildKey(filename)
	}

	var onProgress uploader.ProgressFunc
	// 进度是刷在同一行上的，收尾要把这一行结束掉，后面的输出才不会跟它挤在一起
	endProgress := func() {}
	if !opts.quiet {
		fmt.Fprintf(os.Stderr, "上传 %s (%s) -> %s\n", opts.localPath, humanSize(info.Size()), key)
		p := newProgressPrinter()
		defer p.done()
		endProgress = p.done
		onProgress = p.update
	}

	start := time.Now()
	err = up.Upload(ctx, uploader.UploadInput{
		LocalPath:   opts.localPath,
		Key:         key,
		ContentType: opts.contentType,
		Filename:    filename,
		OnProgress:  onProgress,
	})
	endProgress()
	if err != nil {
		return err
	}

	url := up.PublicURL(key)
	if !opts.quiet {
		fmt.Fprintf(os.Stderr, "完成，耗时 %s\n", time.Since(start).Round(time.Millisecond))
	}
	// stdout 只留这一行，脚本靠它取值
	fmt.Println(url)
	return nil
}
