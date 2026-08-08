// Package config 负责客户端的配置加载。
//
// 配置是 JSON（不是 daemon 那边的 YAML）——客户端刻意不引第三方库，
// 标准库里只有 JSON 解析器。时长字段写成 "30s" 这样的字符串，见 Duration。
//
// 来源按优先级从低到高：默认值 -> 配置文件 -> FTC_ 环境变量。
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DefaultFileName 是配置文件名，在当前目录、二进制所在目录和用户配置目录下都认它。
const DefaultFileName = "file-tunnel-client.json"

// PortableFileName 是二进制旁边额外认的一个名字。
// 把 ftc 和配置放同一个目录拷来拷去（绿色版）时，叫 config.json 更顺手。
const PortableFileName = "config.json"

// Config 是客户端的完整配置。
type Config struct {
	// Server daemon 直连模式的地址，例如 http://127.0.0.1:8080。
	Server string `json:"server"`
	// Token 接口令牌，与 daemon 的 worker.token 是同一个。
	Token string `json:"token"`
	// Timeout 单次 HTTP 请求超时。注意任务本身是异步的，这里只管一次调用。
	Timeout Duration `json:"timeout"`
	// PollInterval 等待任务完成时的轮询间隔。
	PollInterval Duration `json:"poll_interval"`
	// Notify 任务结束时怎么提醒：auto | desktop | bell | off。
	Notify string `json:"notify"`

	// path 是这份配置实际来自哪个文件，空表示没读到文件（全靠环境变量）。只读。
	path string
}

// 提醒方式。
const (
	NotifyAuto    = "auto"    // 能弹系统通知就弹，不能就响铃
	NotifyDesktop = "desktop" // 只弹系统通知
	NotifyBell    = "bell"    // 只响铃
	NotifyOff     = "off"     // 不提醒
)

// Path 返回配置文件的实际路径，没读到文件时为空。
func (c *Config) Path() string { return c.path }

// Default 返回一份带默认值的配置。
func Default() *Config {
	return &Config{
		Server:       "http://127.0.0.1:8080",
		Timeout:      Duration(30 * time.Second),
		PollInterval: Duration(2 * time.Second),
		Notify:       NotifyAuto,
	}
}

// Load 加载配置。path 为空时按 FindFile 的顺序找配置文件，找不到也不报错
// （允许纯靠 FTC_SERVER / FTC_TOKEN 环境变量跑）。
func Load(path string) (*Config, error) {
	cfg := Default()

	if path == "" {
		path = FindFile()
	}
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("读取配置文件 %s: %w", path, err)
		}
		if err := json.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("解析配置文件 %s: %w", path, err)
		}
		cfg.path = path
	}

	applyEnv(cfg)
	cfg.Server = strings.TrimRight(strings.TrimSpace(cfg.Server), "/")
	cfg.Notify = strings.ToLower(strings.TrimSpace(cfg.Notify))
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// FindFile 找配置文件：先看 FTC_CONFIG，再按 SearchPaths 的顺序挨个试，
// 都没有则返回空串（允许纯靠环境变量跑）。
func FindFile() string {
	if v := os.Getenv("FTC_CONFIG"); v != "" {
		return v
	}
	for _, p := range SearchPaths() {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

// SearchPaths 返回自动查找的候选路径，按优先级从高到低：
// 当前目录 -> 二进制所在目录 -> 用户配置目录。
// 二进制所在目录是为了「把 ftc 和配置放一块拷走」这种用法：装到哪都不用再配环境变量。
func SearchPaths() []string {
	paths := []string{DefaultFileName}
	if dir := BinaryDir(); dir != "" {
		paths = append(paths, filepath.Join(dir, DefaultFileName), filepath.Join(dir, PortableFileName))
	}
	if p := UserConfigPath(); p != "" {
		paths = append(paths, p)
	}
	return paths
}

// BinaryDir 返回当前可执行文件所在目录，取不到时返回空串。
// 走一次 EvalSymlinks：ftc 常常是被软链到 PATH 上的，要的是真身旁边那个目录。
func BinaryDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Dir(exe)
}

// UserConfigPath 返回用户配置目录下的配置路径，例如 ~/.config/file-tunnel-client.json。
// 取不到用户配置目录时返回空串。
func UserConfigPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, DefaultFileName)
}

// applyEnv 用 FTC_ 前缀的环境变量覆盖配置。
// token 走环境变量最安全——配置文件容易被顺手提交上去。
func applyEnv(cfg *Config) {
	setStr(&cfg.Server, "FTC_SERVER")
	setStr(&cfg.Token, "FTC_TOKEN")
	setStr(&cfg.Notify, "FTC_NOTIFY")
	setDuration(&cfg.Timeout, "FTC_TIMEOUT")
	setDuration(&cfg.PollInterval, "FTC_POLL_INTERVAL")
}

func setStr(dst *string, env string) {
	if v, ok := os.LookupEnv(env); ok && v != "" {
		*dst = v
	}
}

func setDuration(dst *Duration, env string) {
	if v, ok := os.LookupEnv(env); ok && v != "" {
		if d, err := parseDuration(v); err == nil {
			*dst = Duration(d)
		}
	}
}

// Validate 校验必填项与取值范围。
func (c *Config) Validate() error {
	var errs []error
	if c.Server == "" {
		errs = append(errs, errors.New("server 未配置（或设置 FTC_SERVER）"))
	}
	if c.Token == "" {
		errs = append(errs, errors.New("token 未配置（或设置 FTC_TOKEN）"))
	}
	if c.Timeout <= 0 {
		errs = append(errs, errors.New("timeout 必须大于 0"))
	}
	if c.PollInterval <= 0 {
		errs = append(errs, errors.New("poll_interval 必须大于 0"))
	}
	switch c.Notify {
	case NotifyAuto, NotifyDesktop, NotifyBell, NotifyOff:
	default:
		errs = append(errs, fmt.Errorf("notify 取值只能是 auto/desktop/bell/off，当前是 %q", c.Notify))
	}
	return errors.Join(errs...)
}

// Duration 是 time.Duration 的包装，JSON 里写成 "30s" 这样的字符串，
// 也接受不带单位的纯数字（按秒）。
type Duration time.Duration

// Std 返回标准库类型。
func (d Duration) Std() time.Duration { return time.Duration(d) }

func (d Duration) String() string { return time.Duration(d).String() }

func (d *Duration) UnmarshalJSON(data []byte) error {
	// 先按字符串解；不是字符串就按秒数解，两种写法都容忍
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		s = strings.TrimSpace(string(data))
	}
	parsed, err := parseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(parsed)
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

func parseDuration(s string) (time.Duration, error) {
	if d, err := time.ParseDuration(s); err == nil {
		return d, nil
	}
	secs, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf(`时长格式错误 %q: 应为 "30s" 这样的字符串或秒数`, s)
	}
	return time.Duration(secs * float64(time.Second)), nil
}
