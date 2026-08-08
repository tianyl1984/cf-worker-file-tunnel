// Package config 负责 daemon 的配置加载与校验。
//
// 配置来源按优先级从低到高：默认值 -> YAML 文件 -> 环境变量。
// 密钥类配置（token、R2 access key）建议只走环境变量，不要写进文件。
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config 是 daemon 的完整配置。
type Config struct {
	// DaemonID 本实例标识，用于 worker 侧区分多个 daemon。为空时取主机名。
	DaemonID string `yaml:"daemon_id"`
	// LogLevel debug | info | warn | error。
	LogLevel string `yaml:"log_level"`

	Worker   WorkerConfig   `yaml:"worker"`
	R2       R2Config       `yaml:"r2"`
	Download DownloadConfig `yaml:"download"`
	Docker   DockerConfig   `yaml:"docker"`
	HTTP     HTTPConfig     `yaml:"http"`
}

// WorkerConfig 与 cloudflare worker 建立 WebSocket 长连接的参数。
type WorkerConfig struct {
	// URL worker 的 WebSocket 地址，例如 wss://xxx.workers.dev/api/daemon/ws。
	URL string `yaml:"url"`
	// Token 接入令牌，作为 ?token= 查询参数发送，对应 worker KV 中的 api-token。
	Token string `yaml:"token"`
	// HandshakeTimeout 单次连接握手超时。
	HandshakeTimeout Duration `yaml:"handshake_timeout"`
	// PingInterval 心跳间隔，用于保活并及时发现断线。
	PingInterval Duration `yaml:"ping_interval"`
	// ReconnectMinDelay/ReconnectMaxDelay 断线重连的指数退避区间。
	ReconnectMinDelay Duration `yaml:"reconnect_min_delay"`
	ReconnectMaxDelay Duration `yaml:"reconnect_max_delay"`
}

// R2Config 通过 S3 兼容接口直传 cloudflare R2 的参数。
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
	// KeyPrefix 对象键前缀，worker 未指定 key 时使用。
	KeyPrefix string `yaml:"key_prefix"`
	// PublicBaseURL 桶的公开访问前缀，例如 https://files.example.com 或 r2.dev 的地址。
	// 上传完成后 daemon 用它拼出下载地址回报给 worker——worker 自己不访问对象存储。
	PublicBaseURL string `yaml:"public_base_url"`
	// PartSize 分片上传的分片大小（字节）。
	PartSize int64 `yaml:"part_size"`
	// Concurrency 单个文件分片上传的并发数。
	Concurrency int `yaml:"concurrency"`
}

// DownloadConfig 源文件下载行为。
type DownloadConfig struct {
	// TempDir 下载落盘的临时目录，为空时用系统临时目录。
	TempDir string `yaml:"temp_dir"`
	// MaxConcurrency 同时执行的任务数上限。
	MaxConcurrency int `yaml:"max_concurrency"`
	// MaxBytes 单个文件大小上限（字节），0 表示不限制。
	MaxBytes int64 `yaml:"max_bytes"`
	// Timeout 单个文件的下载超时。
	Timeout Duration `yaml:"timeout"`
	// ProgressInterval 进度上报间隔。
	ProgressInterval Duration `yaml:"progress_interval"`
	// UserAgent 下载时使用的 User-Agent。
	UserAgent string `yaml:"user_agent"`
}

// DockerConfig 「拉取 docker 镜像并导出成 tar」这类任务的行为。
// 关闭时 daemon 不会向 worker 上报 docker 能力，也就不会收到这类任务。
type DockerConfig struct {
	// Enabled 是否启用 docker 镜像任务。宿主机没装 docker 就关掉。
	Enabled bool `yaml:"enabled"`
	// Binary docker 可执行文件，可以写绝对路径。
	Binary string `yaml:"binary"`
	// PullTimeout 单次 docker pull 的超时。
	PullTimeout Duration `yaml:"pull_timeout"`
	// SaveTimeout 单次 docker save 的超时。
	SaveTimeout Duration `yaml:"save_timeout"`
	// Platform 默认的 --platform，例如 linux/amd64。为空则跟随宿主机架构。
	// 任务自带 platform 时以任务的为准。
	Platform string `yaml:"platform"`
	// RemoveAfterSave 导出完成后删掉本地镜像，避免磁盘被拉过的镜像堆满。
	// 如果宿主机上还跑着用到这些镜像的容器，就别开。
	RemoveAfterSave bool `yaml:"remove_after_save"`
}

// HTTPConfig 直连模式：daemon 自己监听一个 HTTP 端口收任务，不经过 worker。
// 认证复用 worker.token，所以开启它不需要额外的密钥。
type HTTPConfig struct {
	// Enabled 是否开启直连模式。默认关闭——端口一开就等于把 daemon 暴露出去了。
	Enabled bool `yaml:"enabled"`
	// Addr 监听地址，例如 127.0.0.1:8080（只给本机）或 :8080（对外）。
	Addr string `yaml:"addr"`
	// ReadHeaderTimeout 读请求头的超时，挡住慢连接占着不放。
	ReadHeaderTimeout Duration `yaml:"read_header_timeout"`
	// TaskTTL 终态任务在内存里保留多久。直连模式的任务状态只在内存里，
	// 进程重启就没了，查不到的任务一律当作不存在。
	TaskTTL Duration `yaml:"task_ttl"`
}

// Default 返回一份带默认值的配置。
func Default() *Config {
	return &Config{
		LogLevel: "info",
		Worker: WorkerConfig{
			HandshakeTimeout:  Duration(10 * time.Second),
			PingInterval:      Duration(30 * time.Second),
			ReconnectMinDelay: Duration(time.Second),
			ReconnectMaxDelay: Duration(60 * time.Second),
		},
		R2: R2Config{
			KeyPrefix:   "files",
			PartSize:    16 << 20, // 16 MiB
			Concurrency: 4,
		},
		Download: DownloadConfig{
			MaxConcurrency:   2,
			Timeout:          Duration(2 * time.Hour),
			ProgressInterval: Duration(3 * time.Second),
			UserAgent:        "file-tunnel-daemon",
		},
		Docker: DockerConfig{
			// 默认开启：启动时会探测 docker 是否可用，用不了会自动降级并只上报 url 能力。
			Enabled:     true,
			Binary:      "docker",
			PullTimeout: Duration(time.Hour),
			SaveTimeout: Duration(time.Hour),
		},
		HTTP: HTTPConfig{
			Enabled:           false,
			Addr:              "127.0.0.1:8080",
			ReadHeaderTimeout: Duration(10 * time.Second),
			TaskTTL:           Duration(24 * time.Hour),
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
	if cfg.DaemonID == "" {
		if host, err := os.Hostname(); err == nil {
			cfg.DaemonID = host
		} else {
			cfg.DaemonID = "unknown"
		}
	}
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

// applyEnv 用 FTD_ 前缀的环境变量覆盖配置。
func applyEnv(cfg *Config) {
	setStr(&cfg.DaemonID, "FTD_DAEMON_ID")
	setStr(&cfg.LogLevel, "FTD_LOG_LEVEL")

	setStr(&cfg.Worker.URL, "FTD_WORKER_URL")
	setStr(&cfg.Worker.Token, "FTD_WORKER_TOKEN")

	setStr(&cfg.R2.AccountID, "FTD_R2_ACCOUNT_ID")
	setStr(&cfg.R2.Endpoint, "FTD_R2_ENDPOINT")
	setStr(&cfg.R2.Bucket, "FTD_R2_BUCKET")
	setStr(&cfg.R2.AccessKeyID, "FTD_R2_ACCESS_KEY_ID")
	setStr(&cfg.R2.SecretAccessKey, "FTD_R2_SECRET_ACCESS_KEY")
	setStr(&cfg.R2.KeyPrefix, "FTD_R2_KEY_PREFIX")
	setStr(&cfg.R2.PublicBaseURL, "FTD_R2_PUBLIC_BASE_URL")

	setStr(&cfg.Download.TempDir, "FTD_TEMP_DIR")
	setInt(&cfg.Download.MaxConcurrency, "FTD_MAX_CONCURRENCY")
	setInt64(&cfg.Download.MaxBytes, "FTD_MAX_BYTES")

	setBool(&cfg.HTTP.Enabled, "FTD_HTTP_ENABLED")
	setStr(&cfg.HTTP.Addr, "FTD_HTTP_ADDR")

	setBool(&cfg.Docker.Enabled, "FTD_DOCKER_ENABLED")
	setStr(&cfg.Docker.Binary, "FTD_DOCKER_BINARY")
	setStr(&cfg.Docker.Platform, "FTD_DOCKER_PLATFORM")
	setBool(&cfg.Docker.RemoveAfterSave, "FTD_DOCKER_REMOVE_AFTER_SAVE")
}

func setStr(dst *string, env string) {
	if v, ok := os.LookupEnv(env); ok && v != "" {
		*dst = v
	}
}

func setInt(dst *int, env string) {
	if v, ok := os.LookupEnv(env); ok && v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			*dst = n
		}
	}
}

func setBool(dst *bool, env string) {
	if v, ok := os.LookupEnv(env); ok && v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			*dst = b
		}
	}
}

func setInt64(dst *int64, env string) {
	if v, ok := os.LookupEnv(env); ok && v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			*dst = n
		}
	}
}

// Validate 校验必填项与取值范围。
func (c *Config) Validate() error {
	var errs []error
	if c.Worker.URL == "" {
		errs = append(errs, errors.New("worker.url 未配置（或设置 FTD_WORKER_URL）"))
	}
	if c.Worker.Token == "" {
		errs = append(errs, errors.New("worker.token 未配置（或设置 FTD_WORKER_TOKEN）"))
	}
	if c.R2.Endpoint == "" {
		errs = append(errs, errors.New("r2.endpoint 或 r2.account_id 至少配置一个"))
	}
	if c.R2.Bucket == "" {
		errs = append(errs, errors.New("r2.bucket 未配置"))
	}
	if c.R2.AccessKeyID == "" || c.R2.SecretAccessKey == "" {
		errs = append(errs, errors.New("r2.access_key_id / r2.secret_access_key 未配置"))
	}
	// 没有它就拼不出下载地址，任务做完了用户也拿不到文件，所以是必填
	if c.R2.PublicBaseURL == "" {
		errs = append(errs, errors.New("r2.public_base_url 未配置（桶的公开访问地址，用于生成下载链接）"))
	} else if u, err := url.Parse(c.R2.PublicBaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs = append(errs, errors.New("r2.public_base_url 必须是 http/https 开头的完整地址"))
	}
	if c.Download.MaxConcurrency <= 0 {
		errs = append(errs, errors.New("download.max_concurrency 必须大于 0"))
	}
	if c.Docker.Enabled && strings.TrimSpace(c.Docker.Binary) == "" {
		errs = append(errs, errors.New("docker.binary 未配置（或把 docker.enabled 设为 false）"))
	}
	if c.HTTP.Enabled && strings.TrimSpace(c.HTTP.Addr) == "" {
		errs = append(errs, errors.New("http.addr 未配置（或把 http.enabled 设为 false）"))
	}
	return errors.Join(errs...)
}
