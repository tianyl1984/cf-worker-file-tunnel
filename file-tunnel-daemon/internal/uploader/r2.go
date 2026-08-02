// Package uploader 通过 S3 兼容接口把本地文件直传 cloudflare R2。
// 走 S3 协议而不是经 worker 中转，是为了避开 worker 的请求体大小与 CPU 时间限制。
package uploader

import (
	"context"
	"fmt"
	"mime"
	"os"
	"path"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	awshttp "github.com/aws/smithy-go/transport/http"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/config"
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

// UploadFile 把 localPath 上传到 key。contentType 为空时按 key 的扩展名推断。
func (u *Uploader) UploadFile(ctx context.Context, localPath, key, contentType string) error {
	f, err := os.Open(localPath)
	if err != nil {
		return fmt.Errorf("打开本地文件: %w", err)
	}
	defer f.Close()

	if contentType == "" {
		contentType = guessContentType(key)
	}
	_, err = u.uploader.Upload(ctx, &s3.PutObjectInput{
		Bucket:      &u.cfg.Bucket,
		Key:         &key,
		Body:        f,
		ContentType: &contentType,
	})
	if err != nil {
		return fmt.Errorf("上传到 R2(%s): %w", key, describeAWSError(err))
	}
	return nil
}

// BuildKey 在 worker 未指定 key 时生成 <前缀>/<taskID>/<文件名>。
func (u *Uploader) BuildKey(taskID, filename string) string {
	filename = sanitizeFilename(filename)
	parts := make([]string, 0, 3)
	if prefix := strings.Trim(u.cfg.KeyPrefix, "/"); prefix != "" {
		parts = append(parts, prefix)
	}
	parts = append(parts, taskID, filename)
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
