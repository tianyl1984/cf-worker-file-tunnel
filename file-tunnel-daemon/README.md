# file-tunnel-daemon

部署在外网服务器上的守护进程。与 cloudflare worker 保持 WebSocket 长连接，接收 worker 下发的
下载指令，在本机把文件拉下来后直传 R2，再把**公开下载地址**回报给 worker 展示给用户。

桶的凭据与公开地址都只配在这里，worker 不接触对象存储。因此 `r2.public_base_url` 必填：
桶要开好公开访问（自定义域名或 r2.dev），否则用户拿到的链接打不开。

## 快速开始

```sh
cp config.example.yaml config.yaml   # 填好 worker.url / r2.* 等
make build
./bin/daemon -config config.yaml
```

密钥建议走环境变量，不要写进配置文件：

```sh
export FTD_WORKER_TOKEN=xxx
export FTD_R2_ACCESS_KEY_ID=xxx
export FTD_R2_SECRET_ACCESS_KEY=xxx
./bin/daemon -config config.yaml
```

## 常用命令

| 命令 | 作用 |
| --- | --- |
| `make build` | 编译到 `bin/daemon` |
| `make build-linux` | 交叉编译 linux/amd64，用于部署到服务器 |
| `make test` | 跑单元测试 |
| `make vet` / `make fmt` | 静态检查 / 格式化 |
| `make all` | fmt + vet + test + build |

## 目录结构

```
cmd/daemon/           程序入口：加载配置、组装依赖、处理退出信号
internal/config/      配置结构、YAML + 环境变量加载、校验
internal/protocol/    worker <-> daemon 的 WebSocket 消息定义（双方共同的契约）
internal/wsclient/    长连接客户端：重连退避、心跳、收发串行化
internal/downloader/  源文件下载到本地临时文件，带进度回调与大小上限
internal/uploader/    通过 S3 兼容接口直传 R2，大文件走分片
internal/task/        任务编排：并发控制、取消、下载->上传->回报
```

## 配置项

见 `config.example.yaml`，每项都有注释。环境变量统一用 `FTD_` 前缀，
优先级高于配置文件（见 `internal/config/config.go` 的 `applyEnv`）。

## 部署

推荐用 systemd 托管：

```ini
# /etc/systemd/system/file-tunnel-daemon.service
[Unit]
Description=file-tunnel daemon
After=network-online.target

[Service]
ExecStart=/opt/file-tunnel/daemon -config /opt/file-tunnel/config.yaml
EnvironmentFile=/opt/file-tunnel/daemon.env
Restart=always
RestartSec=5
User=file-tunnel

[Install]
WantedBy=multi-user.target
```
