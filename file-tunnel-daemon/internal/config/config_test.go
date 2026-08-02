package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadYAMLAndEnvOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
daemon_id: node-a
worker:
  url: wss://example.workers.dev/api/daemon/ws
  token: file-token
  ping_interval: 15s
r2:
  account_id: acc123
  bucket: file-tunnel
  access_key_id: ak
  secret_access_key: sk
  public_base_url: https://files.example.com/
download:
  max_concurrency: 4
  timeout: 90m
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	// 环境变量优先级高于文件
	t.Setenv("FTD_WORKER_TOKEN", "env-token")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}

	if cfg.DaemonID != "node-a" {
		t.Errorf("DaemonID = %q, 期望 node-a", cfg.DaemonID)
	}
	if cfg.Worker.Token != "env-token" {
		t.Errorf("Token = %q, 期望环境变量覆盖为 env-token", cfg.Worker.Token)
	}
	if got := cfg.Worker.PingInterval.Std(); got != 15*time.Second {
		t.Errorf("PingInterval = %v, 期望 15s", got)
	}
	// 文件未指定的项应保留默认值
	if got := cfg.Worker.HandshakeTimeout.Std(); got != 10*time.Second {
		t.Errorf("HandshakeTimeout = %v, 期望默认 10s", got)
	}
	if got := cfg.Download.Timeout.Std(); got != 90*time.Minute {
		t.Errorf("Timeout = %v, 期望 90m", got)
	}
	// endpoint 应由 account_id 推导
	want := "https://acc123.r2.cloudflarestorage.com"
	if cfg.R2.Endpoint != want {
		t.Errorf("Endpoint = %q, 期望 %q", cfg.R2.Endpoint, want)
	}
	// 末尾斜杠要去掉，否则拼下载地址会出现双斜杠
	if cfg.R2.PublicBaseURL != "https://files.example.com" {
		t.Errorf("PublicBaseURL = %q, 期望去掉末尾斜杠", cfg.R2.PublicBaseURL)
	}
}

func TestValidateRejectsBadPublicBaseURL(t *testing.T) {
	cfg := Default()
	cfg.R2.PublicBaseURL = "files.example.com"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "public_base_url") {
		t.Errorf("缺少协议的地址应当校验失败: %v", err)
	}
}

func TestValidateReportsMissingFields(t *testing.T) {
	cfg := Default()
	err := cfg.Validate()
	if err == nil {
		t.Fatal("空配置应当校验失败")
	}
	for _, want := range []string{"worker.url", "worker.token", "r2.bucket", "r2.public_base_url"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误信息未提到 %s: %v", want, err)
		}
	}
}

func TestDurationAcceptsBareSeconds(t *testing.T) {
	var d Duration
	if err := unmarshalYAML(t, "45", &d); err != nil {
		t.Fatalf("解析纯数字失败: %v", err)
	}
	if d.Std() != 45*time.Second {
		t.Errorf("d = %v, 期望 45s", d.Std())
	}
}
