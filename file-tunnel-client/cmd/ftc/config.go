package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-client/internal/config"
)

// configTemplate 是 ftc init 生成的配置模板。
// JSON 不支持注释，所以说明只能放在 README 和这里。
const configTemplate = `{
  "server": "http://127.0.0.1:8080",
  "token": "",
  "timeout": "30s",
  "poll_interval": "2s",
  "notify": "auto"
}
`

func cmdConfig(ctx context.Context, args []string) error {
	fs := newFlagSet("config", "[选项]")
	var opts options
	opts.bind(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(opts.configPath)
	if err != nil {
		return fmt.Errorf("%w\n提示: 用 ftc init 生成配置模板", err)
	}
	if opts.jsonOut {
		// token 不进 JSON 输出，免得随手重定向到文件就泄露了
		return printJSON(map[string]any{
			"config_file":   cfg.Path(),
			"server":        cfg.Server,
			"timeout":       cfg.Timeout.String(),
			"poll_interval": cfg.PollInterval.String(),
			"notify":        cfg.Notify,
		})
	}

	source := cfg.Path()
	if source == "" {
		// 没找到就把找过哪些地方摊开说，省得对着「怎么没读到我的配置」猜
		source = "（没找到，全部来自默认值与环境变量；找过 " + strings.Join(config.SearchPaths(), "、") + "）"
	}
	printTable(os.Stdout, [][]string{
		{"配置文件", source},
		{"server", cfg.Server},
		{"token", maskToken(cfg.Token)},
		{"timeout", cfg.Timeout.String()},
		{"poll_interval", cfg.PollInterval.String()},
		{"notify", cfg.Notify},
	})

	// 顺手探一下活，配置对不对一眼就知道
	cli, _, err := opts.setup()
	if err != nil {
		return err
	}
	if err := cli.Health(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "\n连接 daemon 失败: %v\n提示: 确认 daemon 开了直连模式（http.enabled）且地址端口正确\n", err)
		return errors.New("daemon 不可达")
	}
	fmt.Println("\ndaemon 可达")
	return nil
}

// maskToken 只留头尾各 3 个字符，够核对是不是同一个，又不至于泄露。
func maskToken(token string) string {
	if token == "" {
		return "（未配置）"
	}
	if len(token) <= 8 {
		return "***"
	}
	return token[:3] + "***" + token[len(token)-3:]
}

func cmdInit(args []string) error {
	fs := newFlagSet("init", "[路径]")
	force := fs.Bool("force", false, "目标已存在时覆盖")
	if err := fs.Parse(args); err != nil {
		return err
	}

	path := fs.Arg(0)
	if path == "" {
		path = config.UserConfigPath()
		if path == "" {
			path = config.DefaultFileName
		}
	}
	if _, err := os.Stat(path); err == nil && !*force {
		return fmt.Errorf("%s 已存在（要覆盖加 -force）", path)
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建目录 %s: %w", dir, err)
		}
	}
	// 0600：里面要填 token
	if err := os.WriteFile(path, []byte(configTemplate), 0o600); err != nil {
		return fmt.Errorf("写入 %s: %w", path, err)
	}

	fmt.Printf("已生成 %s\n\n还差最后一步——填上 daemon 的地址和 token：\n  server  daemon 直连模式的地址，例如 http://127.0.0.1:8080\n  token   与 daemon 的 worker.token（FTD_WORKER_TOKEN）是同一个\n\n也可以不写进文件，改用环境变量 FTC_SERVER / FTC_TOKEN。\n填完执行 ftc config 验证。\n", path)
	return nil
}
