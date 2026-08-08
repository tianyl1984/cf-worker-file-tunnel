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
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/docker"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/downloader"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/httpapi"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/protocol"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/task"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/uploader"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/wsclient"
)

// version 由构建时通过 -ldflags "-X main.version=..." 注入。
var version = "dev"

// shutdownTimeout 收到退出信号后等待在途任务收尾的时间。
const shutdownTimeout = 30 * time.Second

// httpShutdownTimeout 直连模式停止接收新请求后，等待在途 HTTP 请求结束的时间。
// 接口都是「提交/查询」这类快请求，不需要留太久。
const httpShutdownTimeout = 5 * time.Second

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
	dk, caps := setupDocker(ctx, cfg.Docker, log)

	client := wsclient.New(cfg.Worker, protocol.Hello{
		DaemonID:       cfg.DaemonID,
		Version:        version,
		MaxConcurrency: cfg.Download.MaxConcurrency,
		Capabilities:   caps,
	}, log.With("mod", "ws"))

	runner := task.NewRunner(cfg.Download, dl, dk, up, client, log.With("mod", "task"))
	client.SetHandler(runner)

	// 直连模式：daemon 自己开一个 HTTP 端口收任务，与 worker 长连接并存，
	// 共用同一个 runner（也就共用并发额度）。端口占不上直接退出，不静默降级。
	var httpSrv *httpapi.Server
	if cfg.HTTP.Enabled {
		httpSrv = httpapi.New(cfg.HTTP, cfg.Worker.Token, runner, log.With("mod", "http"))
		if err := httpSrv.Start(); err != nil {
			return err
		}
	}

	runErr := client.Run(ctx)

	// 先关掉入口，不再受理新任务，再给在途任务留时间收尾。
	if httpSrv != nil {
		httpCtx, cancelHTTP := context.WithTimeout(context.Background(), httpShutdownTimeout)
		if err := httpSrv.Shutdown(httpCtx); err != nil {
			log.Warn("直连模式未能正常关闭", "err", err)
		}
		cancelHTTP()
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := runner.Shutdown(shutdownCtx); err != nil {
		log.Warn("仍有任务未在超时内结束", "err", err)
	}
	log.Info("已退出")
	return runErr
}

// setupDocker 决定本实例要不要接 docker 镜像任务，并返回上报给 worker 的能力列表。
// 配置开着但宿主机上 docker 用不了时降级：只记一条 warn，其余任务照常跑。
func setupDocker(ctx context.Context, cfg config.DockerConfig, log *slog.Logger) (*docker.Puller, []string) {
	caps := []string{protocol.CapURL}
	if !cfg.Enabled {
		log.Info("docker 镜像任务已关闭")
		return nil, caps
	}
	dk := docker.New(cfg)
	if err := dk.Probe(ctx); err != nil {
		log.Warn("docker 不可用，本实例不接收镜像任务", "err", err)
		return nil, caps
	}
	log.Info("docker 可用，本实例可接收镜像任务", "binary", cfg.Binary, "platform", cfg.Platform)
	return dk, append(caps, protocol.CapDocker)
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
