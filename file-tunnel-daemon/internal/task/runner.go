// Package task 把 worker 下发的指令编排成「取到本地 -> 上传 R2 -> 回报」的执行流程。
//
// 「取到本地」这一步按任务类型分流：url 任务走 downloader 下载，
// docker 任务走 docker pull + docker save 导出 tar。之后的上传与回报两者共用。
package task

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/config"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/docker"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/downloader"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/protocol"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/uploader"
)

// Sender 是 runner 回报消息的出口。
// worker 下发的任务回报给 wsclient.Client，直连模式的任务回报给它自己的内存任务表。
type Sender interface {
	SendPayload(msgType string, payload any) error
}

// Runner 实现 wsclient.Handler，负责任务的并发控制与生命周期管理。
type Runner struct {
	cfg config.DownloadConfig
	dl  *downloader.Downloader
	// dk 为 nil 表示本实例不接 docker 镜像任务（没装 docker 或配置里关掉了）。
	dk   *docker.Puller
	up   *uploader.Uploader
	send Sender
	log  *slog.Logger

	// sem 限制同时执行的任务数。
	sem chan struct{}

	mu sync.Mutex
	// running 记录在途任务的取消函数，用于响应 cancel 指令并做重复投递去重。
	running map[string]context.CancelFunc
	// sinks 记录任务各自的回报出口，没登记的走 send（也就是回报给 worker）。
	// 直连模式提交的任务在这里登记自己的内存任务表，进度和终态就不会跑到 worker 去。
	sinks map[string]Sender
	// wg 跟踪所有在途任务，供优雅退出等待。
	wg sync.WaitGroup
}

// NewRunner 创建 Runner。dk 可以为 nil，此时收到 docker 任务会直接回报失败。
func NewRunner(cfg config.DownloadConfig, dl *downloader.Downloader, dk *docker.Puller, up *uploader.Uploader, send Sender, log *slog.Logger) *Runner {
	return &Runner{
		cfg:     cfg,
		dl:      dl,
		dk:      dk,
		up:      up,
		send:    send,
		log:     log,
		sem:     make(chan struct{}, cfg.MaxConcurrency),
		running: make(map[string]context.CancelFunc),
		sinks:   make(map[string]Sender),
	}
}

// HandleMessage 分发 worker 下发的消息。
func (r *Runner) HandleMessage(ctx context.Context, env *protocol.Envelope) error {
	switch env.Type {
	case protocol.TypeWelcome:
		var w protocol.Welcome
		if err := env.DecodePayload(&w); err != nil {
			return fmt.Errorf("解析 welcome: %w", err)
		}
		r.log.Info("worker 已接受连接", "server_time", w.ServerTime)
		return nil

	case protocol.TypeTask:
		var t protocol.Task
		if err := env.DecodePayload(&t); err != nil {
			return fmt.Errorf("解析 task: %w", err)
		}
		return r.accept(&t)

	case protocol.TypeCancel:
		var c protocol.Cancel
		if err := env.DecodePayload(&c); err != nil {
			return fmt.Errorf("解析 cancel: %w", err)
		}
		r.Cancel(c.TaskID)
		return nil

	default:
		return fmt.Errorf("未知消息类型: %s", env.Type)
	}
}

// OnConnected 连接建立回调，目前只记日志。
func (r *Runner) OnConnected(context.Context) {
	r.log.Info("已就绪，等待任务下发")
}

// OnDisconnected 断线时不中断在途任务：回报消息会留在发送队列，重连后补发。
func (r *Runner) OnDisconnected(err error) {
	r.mu.Lock()
	n := len(r.running)
	r.mu.Unlock()
	if n > 0 {
		r.log.Warn("连接断开，在途任务继续执行", "count", n)
	}
}

// accept 校验并启动一条 worker 下发的任务。
// 参数不合法时不返回错误，而是回报一条失败结果——worker 侧要靠它把任务置为终态。
func (r *Runner) accept(t *protocol.Task) error {
	if t.TaskID == "" {
		return errors.New("task_id 为空")
	}
	if err := r.validate(t); err != nil {
		r.report(t.TaskID, nil, 0, err)
		return nil
	}
	r.start(t, nil)
	return nil
}

// Submit 是直连模式的受理入口：校验不过就直接返回错误给调用方（HTTP 层据此回 400），
// 受理之后的进度与终态都回报给 sink，不会发给 worker。
func (r *Runner) Submit(t *protocol.Task, sink Sender) error {
	if t.TaskID == "" {
		return errors.New("task_id 为空")
	}
	if err := r.validate(t); err != nil {
		return err
	}
	r.start(t, sink)
	return nil
}

// start 启动一个已通过校验的任务。sink 为 nil 表示回报给 worker。
func (r *Runner) start(t *protocol.Task, sink Sender) {
	// 用任务自身的 ctx 而不是连接 ctx，断线不影响在途任务。
	taskCtx, cancel := context.WithCancel(context.Background())

	r.mu.Lock()
	if _, exists := r.running[t.TaskID]; exists {
		r.mu.Unlock()
		cancel()
		r.log.Info("任务已在执行，忽略重复下发", "task_id", t.TaskID)
		return
	}
	r.running[t.TaskID] = cancel
	if sink != nil {
		r.sinks[t.TaskID] = sink
	}
	r.mu.Unlock()

	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer r.finish(t.TaskID)

		// 超出并发上限时在此排队，而不是拒绝任务。
		select {
		case r.sem <- struct{}{}:
			defer func() { <-r.sem }()
		case <-taskCtx.Done():
			r.report(t.TaskID, nil, 0, taskCtx.Err())
			return
		}
		r.execute(taskCtx, t)
	}()
}

// validate 按任务类型做下发前的参数校验。
func (r *Runner) validate(t *protocol.Task) error {
	switch t.Kind() {
	case protocol.TypeTaskURL:
		return validateURL(t.URL)
	case protocol.TypeTaskDocker:
		if r.dk == nil {
			return errors.New("本 daemon 未启用 docker 镜像任务")
		}
		return docker.ValidateImage(strings.TrimSpace(t.Image))
	default:
		return fmt.Errorf("不支持的任务类型: %s", t.Type)
	}
}

// source 是「把内容弄到本地」这一步的产物，url 与 docker 两条来源在这里汇合。
type source struct {
	path        string
	size        int64
	contentType string
	cleanup     func()
}

// fetch 按任务类型把内容取到本地临时文件。
func (r *Runner) fetch(ctx context.Context, t *protocol.Task) (*source, error) {
	if t.Kind() == protocol.TypeTaskDocker {
		res, err := r.dk.Fetch(ctx, docker.FetchInput{
			Image:            strings.TrimSpace(t.Image),
			Platform:         t.Platform,
			TempDir:          r.cfg.TempDir,
			MaxBytes:         maxBytesOf(t, r.cfg.MaxBytes),
			ProgressInterval: r.cfg.ProgressInterval.Std(),
			OnProgress: func(stage string, transferred, total int64, detail string) {
				r.progress(t.TaskID, stage, transferred, total, detail)
			},
		})
		if err != nil {
			return nil, err
		}
		return &source{path: res.Path, size: res.Size, contentType: res.ContentType, cleanup: res.Cleanup}, nil
	}

	res, err := r.dl.Download(ctx, t, func(transferred, total int64) {
		r.progress(t.TaskID, protocol.StageDownload, transferred, total, "")
	})
	if err != nil {
		return nil, err
	}
	return &source{path: res.Path, size: res.Size, contentType: res.ContentType, cleanup: res.Cleanup}, nil
}

// execute 执行「取到本地 -> 上传 -> 回报」的完整流程。
func (r *Runner) execute(ctx context.Context, t *protocol.Task) {
	start := time.Now()
	log := r.log.With("task_id", t.TaskID, "type", t.Kind(), "source", sourceOf(t))
	log.Info("任务开始")

	src, err := r.fetch(ctx, t)
	if err != nil {
		log.Error("取源文件失败", "err", err)
		r.report(t.TaskID, nil, time.Since(start), err)
		return
	}
	defer src.cleanup()
	log.Info("源文件已就绪", "size", src.size, "elapsed", time.Since(start))

	key := t.Key
	if key == "" {
		key = r.up.BuildKey(t.TaskID, filenameOf(t))
	}
	contentType := t.ContentType
	if contentType == "" {
		contentType = src.contentType
	}

	r.progress(t.TaskID, protocol.StageUpload, 0, src.size, "")
	// 分片是并发上传的，回调来自多个 goroutine，用 throttler 串行化并按间隔节流。
	uploadProgress := newThrottler(r.cfg.ProgressInterval.Std())
	err = r.up.Upload(ctx, uploader.UploadInput{
		LocalPath:   src.path,
		Key:         key,
		ContentType: contentType,
		Filename:    filenameOf(t),
		OnProgress: func(transferred, total int64) {
			if uploadProgress.allow() {
				r.progress(t.TaskID, protocol.StageUpload, transferred, total, "")
			}
		},
	})
	if err != nil {
		log.Error("上传失败", "key", key, "err", err)
		r.report(t.TaskID, nil, time.Since(start), err)
		return
	}
	r.progress(t.TaskID, protocol.StageUpload, src.size, src.size, "")

	// 下载地址由 daemon 拼出来回报，worker 不需要知道桶的存在。
	downloadURL := r.up.PublicURL(key)
	log.Info("任务完成", "key", key, "size", src.size, "url", downloadURL, "elapsed", time.Since(start))
	r.report(t.TaskID, &protocol.Result{
		OK:          true,
		URL:         downloadURL,
		Key:         key,
		Size:        src.size,
		ContentType: contentType,
	}, time.Since(start), nil)
}

// Cancel 取消一个在途任务。任务不存在时忽略。
func (r *Runner) Cancel(taskID string) {
	r.mu.Lock()
	cancel, ok := r.running[taskID]
	r.mu.Unlock()
	if !ok {
		r.log.Info("收到 cancel，但任务不在执行中", "task_id", taskID)
		return
	}
	r.log.Info("取消任务", "task_id", taskID)
	cancel()
}

// finish 从在途表中移除任务。终态回报在这之前已经发出去了，所以能一起清掉回报出口。
func (r *Runner) finish(taskID string) {
	r.mu.Lock()
	if cancel, ok := r.running[taskID]; ok {
		cancel()
		delete(r.running, taskID)
	}
	delete(r.sinks, taskID)
	r.mu.Unlock()
}

// sinkOf 取任务的回报出口，没登记过的（也就是 worker 下发的）走默认出口。
func (r *Runner) sinkOf(taskID string) Sender {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.sinks[taskID]; ok {
		return s
	}
	return r.send
}

// Shutdown 取消所有在途任务并等待它们退出，或直到 ctx 超时。
func (r *Runner) Shutdown(ctx context.Context) error {
	r.mu.Lock()
	for _, cancel := range r.running {
		cancel()
	}
	r.mu.Unlock()

	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Runner) progress(taskID, stage string, transferred, total int64, detail string) {
	if err := r.sinkOf(taskID).SendPayload(protocol.TypeProgress, protocol.Progress{
		TaskID:      taskID,
		Stage:       stage,
		Transferred: transferred,
		Total:       total,
		Detail:      detail,
	}); err != nil {
		// 进度丢了不影响正确性，只记 debug。
		r.log.Debug("上报进度失败", "task_id", taskID, "err", err)
	}
}

// report 上报任务终态。result 为 nil 表示失败，用 err 填充错误信息。
func (r *Runner) report(taskID string, result *protocol.Result, elapsed time.Duration, err error) {
	if result == nil {
		result = &protocol.Result{OK: false, Error: err.Error()}
	}
	result.TaskID = taskID
	result.ElapsedMS = elapsed.Milliseconds()
	if sendErr := r.sinkOf(taskID).SendPayload(protocol.TypeResult, result); sendErr != nil {
		r.log.Error("上报任务结果失败", "task_id", taskID, "err", sendErr)
	}
}

// validateURL 只放行 http/https，挡掉 file:// 之类的本地协议。
func validateURL(raw string) error {
	if raw == "" {
		return errors.New("url 为空")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("url 非法: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("不支持的协议: %s", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("url 缺少主机名")
	}
	return nil
}

// maxBytesOf 取任务指定的大小上限，没指定则用配置里的默认值。
func maxBytesOf(t *protocol.Task, fallback int64) int64 {
	if t.MaxBytes > 0 {
		return t.MaxBytes
	}
	return fallback
}

// sourceOf 返回任务的来源，只用于日志。
func sourceOf(t *protocol.Task) string {
	if t.Kind() == protocol.TypeTaskDocker {
		return t.Image
	}
	return t.URL
}

// filenameOf 取任务指定的文件名，没有则按类型推断：
// url 任务取路径最后一段，docker 任务由镜像引用拼出 <名字>_<标签>.tar。
func filenameOf(t *protocol.Task) string {
	if t.Filename != "" {
		return t.Filename
	}
	if t.Kind() == protocol.TypeTaskDocker {
		return docker.Filename(strings.TrimSpace(t.Image))
	}
	if u, err := url.Parse(t.URL); err == nil {
		if name := path.Base(u.Path); name != "" && name != "." && name != "/" {
			if unescaped, err := url.PathUnescape(name); err == nil {
				name = unescaped
			}
			return strings.TrimSpace(name)
		}
	}
	return "file"
}
