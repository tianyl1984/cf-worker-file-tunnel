package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeConfig 在临时目录里放一份配置，返回路径。
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), DefaultFileName)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("写配置: %v", err)
	}
	return path
}

func TestLoadFile(t *testing.T) {
	// 环境变量会覆盖文件，先清干净，免得开发机上的变量影响测试
	for _, env := range []string{"FTC_CONFIG", "FTC_SERVER", "FTC_TOKEN", "FTC_NOTIFY", "FTC_TIMEOUT", "FTC_POLL_INTERVAL"} {
		t.Setenv(env, "")
	}
	path := writeConfig(t, `{"server":"https://tunnel.example.com/","token":"abc","poll_interval":"5s"}`)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// 末尾斜杠要去掉，否则拼出来的路径有双斜杠
	if cfg.Server != "https://tunnel.example.com" {
		t.Errorf("server = %q", cfg.Server)
	}
	if cfg.Token != "abc" {
		t.Errorf("token = %q", cfg.Token)
	}
	if cfg.PollInterval.Std() != 5*time.Second {
		t.Errorf("poll_interval = %v", cfg.PollInterval)
	}
	// 文件里没写的项走默认值
	if cfg.Timeout.Std() != 30*time.Second || cfg.Notify != NotifyAuto {
		t.Errorf("默认值没生效: timeout=%v notify=%q", cfg.Timeout, cfg.Notify)
	}
	if cfg.Path() != path {
		t.Errorf("Path() = %q, 期望 %q", cfg.Path(), path)
	}
}

func TestEnvOverridesFile(t *testing.T) {
	path := writeConfig(t, `{"server":"http://file","token":"from-file"}`)
	t.Setenv("FTC_SERVER", "http://env:9000")
	t.Setenv("FTC_TOKEN", "from-env")
	t.Setenv("FTC_POLL_INTERVAL", "1s")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server != "http://env:9000" || cfg.Token != "from-env" {
		t.Errorf("环境变量应覆盖文件: %+v", cfg)
	}
	if cfg.PollInterval.Std() != time.Second {
		t.Errorf("poll_interval = %v", cfg.PollInterval)
	}
}

func TestLoadWithoutFile(t *testing.T) {
	// 切到空目录，确保找不到当前目录下的配置
	t.Chdir(t.TempDir())
	t.Setenv("FTC_CONFIG", "")
	t.Setenv("FTC_SERVER", "http://127.0.0.1:8080")
	t.Setenv("FTC_TOKEN", "tok")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("只有环境变量时也应该能跑: %v", err)
	}
	if cfg.Path() != "" {
		t.Errorf("没读到文件时 Path() 应为空, 得到 %q", cfg.Path())
	}
}

func TestLoadErrors(t *testing.T) {
	t.Setenv("FTC_SERVER", "")
	t.Setenv("FTC_TOKEN", "")

	if _, err := Load(filepath.Join(t.TempDir(), "没有这个文件.json")); err == nil {
		t.Error("指定的配置文件不存在时应报错")
	}
	if _, err := Load(writeConfig(t, `{ 这不是 JSON`)); err == nil {
		t.Error("配置不是合法 JSON 时应报错")
	}
	// token 缺失必须拦下来，否则请求打过去只会拿到 401
	if _, err := Load(writeConfig(t, `{"server":"http://a"}`)); err == nil {
		t.Error("缺 token 应报错")
	}
	if _, err := Load(writeConfig(t, `{"server":"http://a","token":"t","notify":"随便"}`)); err == nil {
		t.Error("notify 取值非法应报错")
	}
}

func TestDurationParsing(t *testing.T) {
	cfg, err := Load(writeConfig(t, `{"server":"http://a","token":"t","timeout":"1m","poll_interval":3}`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Timeout.Std() != time.Minute {
		t.Errorf(`timeout "1m" = %v`, cfg.Timeout)
	}
	// 不带单位的数字按秒处理
	if cfg.PollInterval.Std() != 3*time.Second {
		t.Errorf("poll_interval 3 = %v", cfg.PollInterval)
	}
	if _, err := Load(writeConfig(t, `{"server":"http://a","token":"t","timeout":"一分钟"}`)); err == nil {
		t.Error("时长格式非法应报错")
	}
}

func TestFindFilePrefersCurrentDir(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("FTC_CONFIG", "")
	if got := FindFile(); got != "" {
		t.Errorf("空目录里不该找到配置, 得到 %q", got)
	}

	if err := os.WriteFile(DefaultFileName, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("写配置: %v", err)
	}
	if got := FindFile(); got != DefaultFileName {
		t.Errorf("应优先用当前目录下的配置, 得到 %q", got)
	}

	// FTC_CONFIG 优先级最高
	t.Setenv("FTC_CONFIG", "/somewhere/else.json")
	if got := FindFile(); got != "/somewhere/else.json" {
		t.Errorf("FTC_CONFIG 应优先, 得到 %q", got)
	}
}

func TestSearchPathsIncludesBinaryDir(t *testing.T) {
	dir := BinaryDir()
	if dir == "" {
		t.Skip("取不到可执行文件路径")
	}
	paths := SearchPaths()
	// 顺序是：当前目录 -> 二进制所在目录（两个名字）-> 用户配置目录
	if paths[0] != DefaultFileName {
		t.Errorf("当前目录应排第一, 得到 %q", paths[0])
	}
	want := map[string]bool{
		filepath.Join(dir, DefaultFileName):  false,
		filepath.Join(dir, PortableFileName): false,
	}
	for _, p := range paths {
		if _, ok := want[p]; ok {
			want[p] = true
		}
	}
	for p, found := range want {
		if !found {
			t.Errorf("候选路径里少了 %q: %v", p, paths)
		}
	}
}

func TestFindFileInBinaryDir(t *testing.T) {
	// 换到一个空目录，确保只可能命中二进制旁边那份
	t.Chdir(t.TempDir())
	t.Setenv("FTC_CONFIG", "")

	dir := BinaryDir()
	path := filepath.Join(dir, PortableFileName)
	if _, err := os.Stat(path); err == nil {
		t.Skipf("%s 已存在，跳过以免覆盖", path)
	}
	if err := os.WriteFile(path, []byte(`{"server":"http://a","token":"t"}`), 0o600); err != nil {
		t.Skipf("二进制目录不可写: %v", err)
	}
	defer os.Remove(path)

	if got := FindFile(); got != path {
		t.Errorf("应找到二进制旁边的配置, 得到 %q", got)
	}
	cfg, err := Load("")
	if err != nil || cfg.Server != "http://a" {
		t.Errorf("加载二进制旁边的配置失败: %+v %v", cfg, err)
	}
}
