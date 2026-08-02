// Package docker 用本机的 docker CLI 把镜像拉下来并导出成 tar 文件。
//
// 走 CLI 而不是 docker Engine API，是因为部署环境本来就装了 docker，
// CLI 天然复用宿主机的登录凭据（~/.docker/config.json）与代理设置，
// 引入 SDK 反而要把这些再配一遍。
//
// 产物是一个本地 tar 文件，之后的上传与回报流程与普通下载任务完全一致。
package docker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/config"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/protocol"
)

// tarContentType docker save 的产物是未压缩的 tar。
const tarContentType = "application/x-tar"

// probeTimeout 启动时探测 docker 是否可用的超时。
const probeTimeout = 15 * time.Second

// inspectTimeout 查询镜像大小的超时。
const inspectTimeout = 30 * time.Second

// stderrTailLimit 出错时保留的 stderr 尾部字节数，用于拼错误信息。
const stderrTailLimit = 4 << 10

// ProgressFunc 进度回调。stage 见 protocol.Stage* 常量，total 为 0 表示总量未知，
// detail 是给人看的补充说明（可为空）。
type ProgressFunc func(stage string, transferred, total int64, detail string)

// Result 是一次导出的产物。调用方用完必须调用 Cleanup 删除临时文件。
type Result struct {
	// Path 导出的 tar 文件路径。
	Path string
	// Size tar 文件大小。
	Size int64
	// ContentType 固定是 tar 的 MIME 类型。
	ContentType string
}

// Cleanup 删除临时文件，重复调用安全。
func (r *Result) Cleanup() {
	if r == nil || r.Path == "" {
		return
	}
	_ = os.Remove(r.Path)
}

// FetchInput 是一次「拉取 + 导出」的参数。
type FetchInput struct {
	// Image 镜像引用，例如 nginx:1.27。
	Image string
	// Platform 覆盖配置里的默认 --platform，为空则用配置值。
	Platform string
	// TempDir tar 的落盘目录，为空时用系统临时目录。
	TempDir string
	// MaxBytes 导出文件大小上限，0 表示不限制。
	MaxBytes int64
	// ProgressInterval 进度回调的最小间隔。
	ProgressInterval time.Duration
	// OnProgress 可为 nil。
	OnProgress ProgressFunc
}

// Puller 调用 docker CLI 完成拉取与导出。并发安全（每次调用各起各的进程）。
type Puller struct {
	cfg config.DockerConfig
}

// New 创建 Puller。
func New(cfg config.DockerConfig) *Puller {
	return &Puller{cfg: cfg}
}

// Probe 检查 docker 是否真的能用（CLI 存在且能连上 daemon）。
// daemon 启动时调用一次，用来决定要不要向 worker 上报 docker 能力。
func (p *Puller) Probe(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, p.cfg.Binary, "version", "--format", "{{.Server.Version}}").CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s version: %w: %s", p.cfg.Binary, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Fetch 执行 docker pull -> docker save，返回本地 tar 文件。ctx 取消时中止并清理。
func (p *Puller) Fetch(ctx context.Context, in FetchInput) (*Result, error) {
	image := strings.TrimSpace(in.Image)
	if err := ValidateImage(image); err != nil {
		return nil, err
	}

	platform := in.Platform
	if platform == "" {
		platform = p.cfg.Platform
	}
	if err := p.pull(ctx, image, platform, in); err != nil {
		return nil, err
	}
	if p.cfg.RemoveAfterSave {
		// 无论导出成功与否都清掉，避免拉过的镜像把磁盘占满。
		defer p.remove(image)
	}

	// 镜像体积就是各层解压后大小之和，和 tar 的体积很接近，拿来当进度的分母够用了。
	total := p.imageSize(ctx, image)
	if in.MaxBytes > 0 && total > in.MaxBytes {
		return nil, fmt.Errorf("镜像大小 %d 超过上限 %d", total, in.MaxBytes)
	}
	return p.save(ctx, image, total, in)
}

// pull 执行 docker pull，并把逐层下载进度换算成整体进度上报。
func (p *Puller) pull(ctx context.Context, image, platform string, in FetchInput) error {
	ctx, cancel := withTimeout(ctx, p.cfg.PullTimeout.Std())
	defer cancel()

	args := []string{"pull"}
	if platform != "" {
		args = append(args, "--platform", platform)
	}
	args = append(args, image)

	cmd := exec.CommandContext(ctx, p.cfg.Binary, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("准备 docker pull 输出: %w", err)
	}
	stderr := newTailWriter(stderrTailLimit)
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 docker pull: %w", err)
	}

	tracker := newPullTracker()
	var lastReport time.Time
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		if !tracker.feed(scanner.Text()) || in.OnProgress == nil {
			continue
		}
		if in.ProgressInterval > 0 && time.Since(lastReport) < in.ProgressInterval {
			continue
		}
		transferred, total := tracker.sum()
		in.OnProgress(protocol.StagePull, transferred, total, tracker.detail())
		lastReport = time.Now()
	}
	// scanner 的读取错误不用单独处理：进程退出码才是判断成败的依据。
	// 但停下来之后必须继续把管道抽干，否则 docker 会卡在写阻塞上，Wait 永远不返回。
	_, _ = io.Copy(io.Discard, stdout)

	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("docker pull %s 失败: %w%s", image, err, stderr.suffix())
	}
	if in.OnProgress != nil {
		transferred, total := tracker.sum()
		in.OnProgress(protocol.StagePull, transferred, total, tracker.detail())
	}
	return nil
}

// save 执行 docker save，把 tar 落到临时文件。
func (p *Puller) save(ctx context.Context, image string, total int64, in FetchInput) (*Result, error) {
	ctx, cancel := withTimeout(ctx, p.cfg.SaveTimeout.Std())
	defer cancel()

	tmp, err := os.CreateTemp(tempDir(in.TempDir), "ftd-image-*.tar")
	if err != nil {
		return nil, fmt.Errorf("创建临时文件: %w", err)
	}
	result := &Result{Path: tmp.Name(), ContentType: tarContentType}

	cmd := exec.CommandContext(ctx, p.cfg.Binary, "save", image)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		tmp.Close()
		result.Cleanup()
		return nil, fmt.Errorf("准备 docker save 输出: %w", err)
	}
	stderr := newTailWriter(stderrTailLimit)
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		tmp.Close()
		result.Cleanup()
		return nil, fmt.Errorf("启动 docker save: %w", err)
	}

	written, copyErr := copyWithProgress(tmp, stdout, total, in)
	// 复制出错时要先把管道抽干，否则 docker 会卡在写阻塞上，Wait 永远不返回。
	if copyErr != nil {
		_, _ = io.Copy(io.Discard, stdout)
	}
	waitErr := cmd.Wait()
	closeErr := tmp.Close()

	switch {
	case copyErr != nil:
		result.Cleanup()
		return nil, copyErr
	case waitErr != nil:
		result.Cleanup()
		return nil, fmt.Errorf("docker save %s 失败: %w%s", image, waitErr, stderr.suffix())
	case closeErr != nil:
		result.Cleanup()
		return nil, fmt.Errorf("关闭临时文件: %w", closeErr)
	}

	result.Size = written
	if in.OnProgress != nil {
		in.OnProgress(protocol.StageSave, written, written, "")
	}
	return result, nil
}

// copyWithProgress 把 docker save 的输出写进文件，边写边报进度并检查大小上限。
func copyWithProgress(dst io.Writer, src io.Reader, total int64, in FetchInput) (int64, error) {
	buf := make([]byte, 256<<10)
	var written int64
	lastReport := time.Now()

	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			if in.MaxBytes > 0 && written+int64(n) > in.MaxBytes {
				return written, fmt.Errorf("导出中止：已超过大小上限 %d", in.MaxBytes)
			}
			if _, err := dst.Write(buf[:n]); err != nil {
				return written, fmt.Errorf("写入临时文件: %w", err)
			}
			written += int64(n)
			if in.OnProgress != nil && time.Since(lastReport) >= in.ProgressInterval {
				in.OnProgress(protocol.StageSave, written, max(total, written), "")
				lastReport = time.Now()
			}
		}
		if readErr == io.EOF {
			return written, nil
		}
		if readErr != nil {
			return written, fmt.Errorf("读取 docker save 输出: %w", readErr)
		}
	}
}

// imageSize 查镜像体积。查不到返回 0，只影响进度显示，不影响任务。
func (p *Puller) imageSize(ctx context.Context, image string) int64 {
	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, p.cfg.Binary, "image", "inspect", "--format", "{{.Size}}", image).Output()
	if err != nil {
		return 0
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || size < 0 {
		return 0
	}
	return size
}

// remove 删除本地镜像。删不掉只记不报错——tar 已经导出来了，任务本身是成功的。
func (p *Puller) remove(image string) {
	ctx, cancel := context.WithTimeout(context.Background(), inspectTimeout)
	defer cancel()
	_ = exec.CommandContext(ctx, p.cfg.Binary, "image", "rm", image).Run()
}

// ValidateImage 校验镜像引用。命令是直接 exec 的、不过 shell，
// 所以这里挡的不是注入，而是「以 - 开头会被 docker 当成参数」这类歧义输入。
func ValidateImage(image string) error {
	if image == "" {
		return errors.New("镜像名为空")
	}
	if len(image) > 512 {
		return errors.New("镜像名过长")
	}
	if strings.HasPrefix(image, "-") {
		return errors.New("镜像名不能以 - 开头")
	}
	for _, r := range image {
		if r <= ' ' || r > '~' {
			return fmt.Errorf("镜像名含非法字符: %q", r)
		}
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-:/@", r) {
			return fmt.Errorf("镜像名含非法字符: %q", r)
		}
	}
	return nil
}

// Filename 由镜像引用推导出 tar 的文件名，例如：
//
//	nginx                     -> nginx_latest.tar
//	ghcr.io/org/app:v1.2      -> app_v1.2.tar
//	nginx@sha256:abcdef...    -> nginx_sha256-abcdef123456.tar
func Filename(image string) string {
	ref := strings.TrimSpace(image)
	tag := "latest"

	// 摘要引用：@ 后面是 <算法>:<十六进制>，取前 12 位够区分了。
	if i := strings.LastIndex(ref, "@"); i > 0 {
		digest := ref[i+1:]
		ref = ref[:i]
		if algo, hex, ok := strings.Cut(digest, ":"); ok {
			tag = algo + "-" + truncate(hex, 12)
		} else {
			tag = truncate(digest, 12)
		}
	} else if i := strings.LastIndex(ref, ":"); i > 0 && !strings.Contains(ref[i+1:], "/") {
		// 注意 registry 的端口号也带冒号（host:5000/repo），所以要求冒号后面不能再有 /。
		tag = ref[i+1:]
		ref = ref[:i]
	}

	name := ref
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	if name == "" {
		name = "image"
	}
	return sanitize(name) + "_" + sanitize(tag) + ".tar"
}

// sanitize 把不适合出现在文件名里的字符换成下划线。
func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
			continue
		}
		b.WriteByte('_')
	}
	out := strings.Trim(b.String(), "._")
	if out == "" {
		return "image"
	}
	return out
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// withTimeout 在 d 大于 0 时给 ctx 套一层超时。
func withTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}

// tempDir 与 downloader 保持一致：目录建不出来就退回系统临时目录。
func tempDir(dir string) string {
	if dir == "" {
		return ""
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ""
	}
	return filepath.Clean(dir)
}

// tailWriter 只保留最后 limit 个字节。docker 的错误提示都在末尾，
// 而 pull 失败时前面可能已经刷了一堆进度行，全存下来没意义。
type tailWriter struct {
	limit int
	buf   []byte
}

func newTailWriter(limit int) *tailWriter {
	return &tailWriter{limit: limit}
}

func (w *tailWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	if len(w.buf) > w.limit {
		w.buf = w.buf[len(w.buf)-w.limit:]
	}
	return len(p), nil
}

// suffix 返回可直接拼在错误信息后面的片段，没内容时返回空串。
func (w *tailWriter) suffix() string {
	s := strings.TrimSpace(string(w.buf))
	if s == "" {
		return ""
	}
	return ": " + s
}
