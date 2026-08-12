// Package uploader 通过 S3 兼容接口把本地文件直传 cloudflare R2。
// 与 file-tunnel-daemon 的同名包是同一套逻辑，只是 ftu 是独立 module，
// 引不到 daemon 的 internal 包，只能各存一份。
package uploader

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/url"
	"os"
	"path"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	awshttp "github.com/aws/smithy-go/transport/http"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-uploader/internal/config"
)

// r2Region R2 不分区域，S3 SDK 要求必须填一个，固定用 auto。
const r2Region = "auto"

// Uploader 封装 R2 上传。并发安全。
type Uploader struct {
	cfg      config.R2Config
	uploader *manager.Uploader
}

// New 用配置创建 Uploader。
func New(ctx context.Context, cfg config.R2Config) (*Uploader, error) {
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithRegion(r2Region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(
			cfg.AccessKeyID, cfg.SecretAccessKey, "",
		)),
	)
	if err != nil {
		return nil, fmt.Errorf("初始化 AWS 配置: %w", err)
	}

	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = &cfg.Endpoint
		o.UsePathStyle = true
		// R2 不支持 SDK 默认开启的 CRC32 校验头，改成仅在显式要求时计算/校验。
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})

	up := manager.NewUploader(client, func(u *manager.Uploader) {
		u.PartSize = cfg.PartSize
		u.Concurrency = cfg.Concurrency
	})
	return &Uploader{cfg: cfg, uploader: up}, nil
}

// UploadInput 是一次上传的参数。
type UploadInput struct {
	// LocalPath 待上传的本地文件。
	LocalPath string
	// Key R2 中的对象键。
	Key string
	// ContentType 为空时按 Key 的扩展名推断。
	ContentType string
	// Filename 用于对象上的 Content-Disposition。文件是直接从桶下载的，
	// 这个头必须在上传时就写死，否则浏览器会内联打开而不是保存。为空则不设置。
	Filename string
	// OnProgress 可为 nil；不为 nil 时会被并发调用，见 ProgressFunc 的说明。
	OnProgress ProgressFunc
}

// Upload 把本地文件传到 R2。
func (u *Uploader) Upload(ctx context.Context, in UploadInput) error {
	f, err := os.Open(in.LocalPath)
	if err != nil {
		return fmt.Errorf("打开本地文件: %w", err)
	}
	defer f.Close()

	contentType := in.ContentType
	if contentType == "" {
		contentType = guessContentType(in.Key)
	}

	var body io.Reader = f
	if in.OnProgress != nil {
		info, err := f.Stat()
		if err != nil {
			return fmt.Errorf("读取文件信息: %w", err)
		}
		body = newProgressReader(f, info.Size(), in.OnProgress)
	}

	input := &s3.PutObjectInput{
		Bucket:      &u.cfg.Bucket,
		Key:         &in.Key,
		Body:        body,
		ContentType: &contentType,
	}
	if in.Filename != "" {
		disposition := contentDisposition(in.Filename)
		input.ContentDisposition = &disposition
	}
	if _, err := u.uploader.Upload(ctx, input); err != nil {
		return fmt.Errorf("上传到 R2(%s): %w", in.Key, describeAWSError(err))
	}
	return nil
}

// PublicURL 把对象键拼成公开下载地址。
func (u *Uploader) PublicURL(key string) string {
	segments := strings.Split(key, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	return u.cfg.PublicBaseURL + "/" + strings.Join(segments, "/")
}

// contentDisposition 让浏览器点击即下载。文件名可能含中文，
// ASCII 版本兜底，filename* 给支持 RFC 5987 的浏览器。
func contentDisposition(filename string) string {
	var ascii strings.Builder
	for _, r := range filename {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			ascii.WriteByte('_')
			continue
		}
		ascii.WriteRune(r)
	}
	return fmt.Sprintf("attachment; filename=%q; filename*=UTF-8''%s", ascii.String(), url.PathEscape(filename))
}

// BuildKey 在命令行未用 -key 指定时生成 <前缀>/<文件名>。
// daemon 那边中间还夹了一层任务 ID，ftu 没有任务的概念，
// 所以同名文件传两次是直接覆盖——需要区分就自己用 -key 指定。
func (u *Uploader) BuildKey(filename string) string {
	filename = sanitizeFilename(filename)
	parts := make([]string, 0, 2)
	if prefix := strings.Trim(u.cfg.KeyPrefix, "/"); prefix != "" {
		parts = append(parts, prefix)
	}
	parts = append(parts, filename)
	return strings.Join(parts, "/")
}

// sanitizeFilename 去掉路径分隔符等会影响对象键结构的字符。
func sanitizeFilename(name string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == "/" {
		return "file"
	}
	return name
}

func guessContentType(key string) string {
	if ct := mime.TypeByExtension(path.Ext(key)); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

// describeAWSError 把 SDK 的响应错误补上 HTTP 状态码，便于排查 R2 的鉴权/桶名问题。
func describeAWSError(err error) error {
	var respErr *awshttp.ResponseError
	if ok := asResponseError(err, &respErr); ok {
		return fmt.Errorf("HTTP %d: %w", respErr.HTTPStatusCode(), err)
	}
	return err
}
