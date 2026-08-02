package config

import (
	"fmt"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration 是 time.Duration 的包装类型。
// yaml.v3 不认识 "30s" / "2h" 这类字符串，这里补上解析，让配置文件写起来自然。
// 也接受纯数字，按秒处理。
type Duration time.Duration

// Std 返回标准库类型，方便传给 time 包的 API。
func (d Duration) Std() time.Duration { return time.Duration(d) }

func (d Duration) String() string { return time.Duration(d).String() }

// UnmarshalYAML 支持 "1s"、"2h30m" 等字符串以及不带单位的纯数字（按秒）。
// 注意：yaml.v3 会把标量 45 也解成字符串 "45"，所以统一按字符串处理，
// ParseDuration 失败时再按秒数解析。
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	var s string
	if err := node.Decode(&s); err != nil {
		return fmt.Errorf(`时长格式错误: 应为 "30s" 这样的字符串或秒数`)
	}
	if parsed, err := time.ParseDuration(s); err == nil {
		*d = Duration(parsed)
		return nil
	}
	secs, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf(`时长格式错误 %q: 应为 "30s" 这样的字符串或秒数`, s)
	}
	*d = Duration(time.Duration(secs * float64(time.Second)))
	return nil
}

// MarshalYAML 以人类可读的形式输出，便于 dump 配置排查问题。
func (d Duration) MarshalYAML() (any, error) {
	return time.Duration(d).String(), nil
}
