# file-tunnel-daemon

部署在外网服务器上的守护进程。与 cloudflare worker 保持 WebSocket 长连接，接收 worker 下发的
搬运指令，在本机把内容取到本地后直传 R2，再把**公开下载地址**回报给 worker 展示给用户。

支持两种任务：

| 类型 | daemon 做什么 | 产物 |
| --- | --- | --- |
| `url` | 从 http/https 地址下载 | 源文件 |
| `docker` | `docker pull` 拉镜像，再 `docker save` 导出 | `<镜像>_<标签>.tar` |

docker 任务需要本机装好 docker 且当前用户能用（一般是加进 `docker` 组）。启动时会探测一次，
用不了就只上报 `url` 能力，worker 不会把镜像任务派过来，普通下载不受影响。

桶的凭据与公开地址都只配在这里，worker 不接触对象存储。因此 `r2.public_base_url` 必填：
桶要开好公开访问（自定义域名或 r2.dev），否则用户拿到的链接打不开。

## 快速开始（本地跑）

```sh
cp config.example.yaml config.yaml   # 填好 worker.url / r2.* 等
make build
./bin/file_tunnel_daemon -config config.yaml
```

密钥建议走环境变量，不要写进配置文件：

```sh
export FTD_WORKER_TOKEN=xxx
export FTD_R2_ACCESS_KEY_ID=xxx
export FTD_R2_SECRET_ACCESS_KEY=xxx
./bin/file_tunnel_daemon -config config.yaml
```

## 部署到服务器

`install.sh` 一条命令搞定编译、装 systemd 服务、开机自启：

```sh
sudo ./install.sh
```

装完的样子：

| 路径 | 是什么 |
| --- | --- |
| `/usr/local/bin/file_tunnel_daemon` | 二进制 |
| `/etc/file_tunnel_daemon/config.yaml` | 配置 |
| `/etc/file_tunnel_daemon/daemon.env` | 密钥（0600，只有 root 能读） |
| `/var/lib/file_tunnel_daemon/tmp` | 下载与 `docker save` 的落盘目录 |
| `file_tunnel_daemon.service` | systemd 服务，以 `file-tunnel` 账号运行 |

首次安装会生成配置模板但**不会启动**（里面还没填 token，起来也是白起）。填完再启动：

```sh
sudo vi /etc/file_tunnel_daemon/config.yaml
sudo vi /etc/file_tunnel_daemon/daemon.env
sudo systemctl start file_tunnel_daemon
```

之后每次升级重跑 `sudo ./install.sh` 即可：换二进制并重启，**不会覆盖已有配置**。

服务器上没装 Go 的话，在开发机上交叉编译好再传过去：

```sh
make build-linux                                    # 开发机
scp bin/file_tunnel_daemon-linux-amd64 server:/tmp/  # 传过去
sudo ./install.sh --binary /tmp/file_tunnel_daemon-linux-amd64   # 服务器上
```

其它选项见 `./install.sh --help`（`--uninstall` 卸载、`--user` 换运行账号等）。

> docker 镜像任务需要服务账号能访问 docker，脚本会自动把 `file-tunnel` 加进 `docker` 组。
> **docker 组等同于 root 权限**，不需要这类任务的话，把 `docker.enabled` 设为 `false`
> 并执行 `sudo gpasswd -d file-tunnel docker`。

## 常用命令

| 命令 | 作用 |
| --- | --- |
| `make build` | 编译到 `bin/file_tunnel_daemon` |
| `make build-linux` | 交叉编译 linux/amd64，用于部署到服务器 |
| `make install` | 编译并装成 systemd 服务（只能在部署机上跑） |
| `make uninstall` | 卸载服务，保留配置与数据 |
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
internal/docker/      调 docker CLI 拉镜像并导出 tar，解析 pull 输出换算进度
internal/uploader/    通过 S3 兼容接口直传 R2，大文件走分片
internal/task/        任务编排：并发控制、取消、取到本地->上传->回报
```

## 配置项

见 `config.example.yaml`，每项都有注释。环境变量统一用 `FTD_` 前缀，
优先级高于配置文件（见 `internal/config/config.go` 的 `applyEnv`）。

systemd 的 unit 文件由 `install.sh` 生成，要改（比如加代理环境变量、调整加固选项）
就直接改脚本里的 `install_unit`，别改生成出来的 `/etc/systemd/system/file_tunnel_daemon.service`
——下次重跑安装会被覆盖。
