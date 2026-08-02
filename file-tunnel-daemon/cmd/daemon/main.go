// Command daemon 是 file-tunnel 的服务端守护进程：
// 与 cloudflare worker 保持 WebSocket 长连接，接收下发的指令，
// 在本机下载文件后直传 R2，并把对象键回报给 worker 生成下载地址。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/config"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/downloader"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/protocol"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/task"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/uploader"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/wsclient"
)

// version 由构建时通过 -ldflags "-X main.version=..." 注入。
var version = "dev"

// shutdownTimeout 收到退出信号后等待在途任务收尾的时间。
const shutdownTimeout = 30 * time.Second

func main() {
	var (
		configPath  = flag.String("config", "", "配置文件路径（YAML），留空则只用环境变量")
		showVersion = flag.Bool("version", false, "打印版本后退出")
	)
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}

	if err := run(*configPath); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("daemon 退出", "err", err)
		os.Exit(1)
	}
}

func run(configPath string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	log := newLogger(cfg.LogLevel)
	log.Info("file-tunnel-daemon 启动", "version", version, "daemon_id", cfg.DaemonID)

	// 收到 SIGINT/SIGTERM 时取消根 ctx，触发各组件退出。
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	up, err := uploader.New(ctx, cfg.R2)
	if err != nil {
		return err
	}
	dl := downloader.New(cfg.Download)

	client := wsclient.New(cfg.Worker, protocol.Hello{
		DaemonID:       cfg.DaemonID,
		Version:        version,
		MaxConcurrency: cfg.Download.MaxConcurrency,
	}, log.With("mod", "ws"))

	runner := task.NewRunner(cfg.Download, dl, up, client, log.With("mod", "task"))
	client.SetHandler(runner)

	runErr := client.Run(ctx)

	// 连接循环结束后，给在途任务一段时间收尾。
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := runner.Shutdown(shutdownCtx); err != nil {
		log.Warn("仍有任务未在超时内结束", "err", err)
	}
	log.Info("已退出")
	return runErr
}

// newLogger 构造输出到 stderr 的结构化日志器。
func newLogger(level string) *slog.Logger {
	var lv slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lv = slog.LevelDebug
	case "warn":
		lv = slog.LevelWarn
	case "error":
		lv = slog.LevelError
	default:
		lv = slog.LevelInfo
	}
	handler := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lv})
	logger := slog.New(handler)
	slog.SetDefault(logger)
	return logger
}
