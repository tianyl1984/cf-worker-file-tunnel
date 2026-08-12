package config

import (
	"os"
	"path/filepath"
	"testing"
)

// writeConfig 把内容写进临时文件并返回路径。
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("写临时配置失败: %v", err)
	}
	return path
}

// daemon 的完整配置应该能被直接读进来，多出来的段落忽略掉即可。
func TestLoadDaemonConfig(t *testing.T) {
	path := writeConfig(t, `
daemon_id: "test"
log_level: info
worker:
  url: "wss://example.com/api/daemon/ws"
  token: "t"
  ping_interval: 30s
r2:
  account_id: "acc"
  bucket: "b"
  access_key_id: "ak"
  secret_access_key: "sk"
  key_prefix: "files"
  public_base_url: "https://files.example.com/"
download:
  max_concurrency: 2
  timeout: 2h
docker:
  enabled: true
http:
  enabled: false
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if got, want := cfg.R2.Endpoint, "https://acc.r2.cloudflarestorage.com"; got != want {
		t.Errorf("endpoint = %q, 期望 %q", got, want)
	}
	// 末尾斜杠必须去掉，否则拼出来的下载地址有双斜杠
	if got, want := cfg.R2.PublicBaseURL, "https://files.example.com"; got != want {
		t.Errorf("public_base_url = %q, 期望 %q", got, want)
	}
	if cfg.R2.PartSize != 16<<20 || cfg.R2.Concurrency != 4 {
		t.Errorf("默认值没生效: part_size=%d concurrency=%d", cfg.R2.PartSize, cfg.R2.Concurrency)
	}
}

// 密钥走环境变量，FTU_ 优先于 daemon 的 FTD_。
func TestLoadEnvOverride(t *testing.T) {
	path := writeConfig(t, `
r2:
  endpoint: "https://example.r2.cloudflarestorage.com"
  bucket: "b"
  public_base_url: "https://files.example.com"
`)
	t.Setenv("FTD_R2_ACCESS_KEY_ID", "from-ftd")
	t.Setenv("FTD_R2_SECRET_ACCESS_KEY", "sk")
	t.Setenv("FTU_R2_ACCESS_KEY_ID", "from-ftu")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if got := cfg.R2.AccessKeyID; got != "from-ftu" {
		t.Errorf("access_key_id = %q, 期望 FTU_ 优先", got)
	}
	if got := cfg.R2.SecretAccessKey; got != "sk" {
		t.Errorf("secret_access_key = %q, 期望取 FTD_ 的值", got)
	}
}

func TestValidateMissing(t *testing.T) {
	path := writeConfig(t, "r2:\n  bucket: \"\"\n")
	if _, err := Load(path); err == nil {
		t.Fatal("缺必填项时应该报错")
	}
}

func TestValidateBadPublicBaseURL(t *testing.T) {
	path := writeConfig(t, `
r2:
  endpoint: "https://example.r2.cloudflarestorage.com"
  bucket: "b"
  access_key_id: "ak"
  secret_access_key: "sk"
  public_base_url: "files.example.com"
`)
	if _, err := Load(path); err == nil {
		t.Fatal("public_base_url 不带协议时应该报错")
	}
}
