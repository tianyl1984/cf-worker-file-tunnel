package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// unmarshalYAML 是测试里解析单个 YAML 标量的小工具。
func unmarshalYAML(t *testing.T, doc string, v any) error {
	t.Helper()
	return yaml.Unmarshal([]byte(doc), v)
}
