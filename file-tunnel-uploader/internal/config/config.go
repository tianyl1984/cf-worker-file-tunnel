// Package config 加载 ftu 的配置。
//
// 配置文件格式与 file-tunnel-daemon 完全一致（同一份 config.yaml 可以直接拿来用），
// 只是 ftu 只用得上 r2 这一段，其余字段（worker、download、docker、http）读到了也会忽略。
//
// 来源按优先级从低到高：默认值 -> YAML 文件 -> 环境变量。
// 密钥建议只走环境变量，不要写进文件。
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config 是 ftu 用到的那部分配置。
// 字段名与 daemon 的 config.Config 保持一致，多出来的段落由 yaml 解析时自动忽略。
type Config struct {
	R2 R2Config `yaml:"r2"`
}

// R2Config 通过 S3 兼容接口直传 cloudflare R2 的参数，与 daemon 侧同名结构一一对应。
type R2Config struct {
	// AccountID cloudflare 账号 ID，用于拼接 endpoint。与 Endpoint 二选一。
	AccountID string `yaml:"account_id"`
	// Endpoint 完整的 S3 endpoint，留空时由 AccountID 推导。
	Endpoint string `yaml:"endpoint"`
	// Bucket R2 存储桶名。
	Bucket string `yaml:"bucket"`
	// AccessKeyID/SecretAccessKey R2 API 令牌。
	AccessKeyID     string `yaml:"access_key_id"`
	SecretAccessKey string `yaml:"secret_access_key"`
	// KeyPrefix 对象键前缀，命令行未用 -key 指定时使用。
	KeyPrefix string `yaml:"key_prefix"`
	// PublicBaseURL 桶的公开访问前缀，例如 https://files.example.com。
	// 上传完成后用它拼出下载地址打到 stdout。
	PublicBaseURL string `yaml:"public_base_url"`
	// PartSize 分片上传的分片大小（字节）。
	PartSize int64 `yaml:"part_size"`
	// Concurrency 单个文件分片上传的并发数。
	Concurrency int `yaml:"concurrency"`
}

// Default 返回一份带默认值的配置，与 daemon 的默认值保持一致。
func Default() *Config {
	return &Config{
		R2: R2Config{
			KeyPrefix:   "files",
			PartSize:    16 << 20, // 16 MiB
			Concurrency: 4,
		},
	}
}

// Load 读取配置：先加载 path 指向的 YAML（path 为空则跳过），再套用环境变量覆盖。
func Load(path string) (*Config, error) {
	cfg := Default()
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("读取配置文件 %s: %w", path, err)
		}
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("解析配置文件 %s: %w", path, err)
		}
	}
	applyEnv(cfg)
	if cfg.R2.Endpoint == "" && cfg.R2.AccountID != "" {
		cfg.R2.Endpoint = fmt.Sprintf("https://%s.r2.cloudflarestorage.com", cfg.R2.AccountID)
	}
	// 下载地址是 <前缀>/<对象键> 直接拼出来的，末尾多一个斜杠会拼出双斜杠
	cfg.R2.PublicBaseURL = strings.TrimRight(cfg.R2.PublicBaseURL, "/")
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// applyEnv 用环境变量覆盖配置。
// 每项都认两个名字：FTU_ 是本命令自己的，FTD_ 与 daemon 同名——
// 部署机上本来就注入了 daemon 的那套密钥，直接复用免得再配一遍。FTU_ 优先。
func applyEnv(cfg *Config) {
	setStr(&cfg.R2.AccountID, "FTU_R2_ACCOUNT_ID", "FTD_R2_ACCOUNT_ID")
	setStr(&cfg.R2.Endpoint, "FTU_R2_ENDPOINT", "FTD_R2_ENDPOINT")
	setStr(&cfg.R2.Bucket, "FTU_R2_BUCKET", "FTD_R2_BUCKET")
	setStr(&cfg.R2.AccessKeyID, "FTU_R2_ACCESS_KEY_ID", "FTD_R2_ACCESS_KEY_ID")
	setStr(&cfg.R2.SecretAccessKey, "FTU_R2_SECRET_ACCESS_KEY", "FTD_R2_SECRET_ACCESS_KEY")
	setStr(&cfg.R2.KeyPrefix, "FTU_R2_KEY_PREFIX", "FTD_R2_KEY_PREFIX")
	setStr(&cfg.R2.PublicBaseURL, "FTU_R2_PUBLIC_BASE_URL", "FTD_R2_PUBLIC_BASE_URL")
	setInt(&cfg.R2.Concurrency, "FTU_R2_CONCURRENCY")
	setInt64(&cfg.R2.PartSize, "FTU_R2_PART_SIZE")
}

// setStr 按给定顺序取第一个非空的环境变量。
func setStr(dst *string, envs ...string) {
	for _, env := range envs {
		if v, ok := os.LookupEnv(env); ok && v != "" {
			*dst = v
			return
		}
	}
}

func setInt(dst *int, envs ...string) {
	var s string
	setStr(&s, envs...)
	if n, err := strconv.Atoi(s); err == nil {
		*dst = n
	}
}

func setInt64(dst *int64, envs ...string) {
	var s string
	setStr(&s, envs...)
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		*dst = n
	}
}

// Validate 校验必填项与取值范围。只管 r2 这一段。
func (c *Config) Validate() error {
	var errs []error
	if c.R2.Endpoint == "" {
		errs = append(errs, errors.New("r2.endpoint 或 r2.account_id 至少配置一个"))
	}
	if c.R2.Bucket == "" {
		errs = append(errs, errors.New("r2.bucket 未配置"))
	}
	if c.R2.AccessKeyID == "" || c.R2.SecretAccessKey == "" {
		errs = append(errs, errors.New("r2.access_key_id / r2.secret_access_key 未配置"))
	}
	// 没有它就拼不出下载地址，传上去了也拿不到文件，所以是必填
	if c.R2.PublicBaseURL == "" {
		errs = append(errs, errors.New("r2.public_base_url 未配置（桶的公开访问地址，用于生成下载链接）"))
	} else if u, err := url.Parse(c.R2.PublicBaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs = append(errs, errors.New("r2.public_base_url 必须是 http/https 开头的完整地址"))
	}
	if c.R2.PartSize <= 0 {
		errs = append(errs, errors.New("r2.part_size 必须大于 0"))
	}
	if c.R2.Concurrency <= 0 {
		errs = append(errs, errors.New("r2.concurrency 必须大于 0"))
	}
	return errors.Join(errs...)
}
