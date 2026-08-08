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

除了接 worker 下发的任务，daemon 还可以开一个 HTTP 端口直接收任务，见下面的[直连模式](#直连模式)。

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

## 直连模式

不想经过 worker（比如写脚本批量搬东西）时，可以让 daemon 自己监听一个 HTTP 端口收任务：

```yaml
http:
  enabled: true
  addr: "127.0.0.1:8080"
```

要点：

- **认证复用 `worker.token`**（也就是 `FTD_WORKER_TOKEN`），不用另配密钥。
- 与 worker 长连接**并存**，两种入口共用同一个 `download.max_concurrency` 额度。
- 直连提交的任务**不会出现在 worker 的任务列表里**，进度和结果只在本地这套接口里查。
- 任务状态存在内存里，进程重启就没了（文件还在桶里，只是状态查不到）。
  终态任务保留 `http.task_ttl`（默认 24h）后自动清掉。
- `addr` 写 `127.0.0.1:8080` 只监听本机；要给外部调用就写 `:8080`，
  并自己在前面挡一层（防火墙或反向代理 + TLS）——token 是明文传的。

### 接口

令牌三种带法都行：`Authorization: Bearer <token>`、`X-Ftd-Token: <token>`、`?token=<token>`。
响应都是 JSON，失败时是 `{"error":"..."}` 并配对应的 HTTP 状态码。

| 方法 | 路径 | 作用 |
| --- | --- | --- |
| POST | `/api/tasks` | 提交任务，返回 202 + 任务快照 |
| GET | `/api/tasks/{id}` | 查单个任务，完成后 `url` 字段就是下载地址 |
| GET | `/api/tasks` | 列出任务，按创建时间倒序 |
| POST | `/api/tasks/{id}/cancel` | 取消在途任务，已结束返回 409 |
| GET | `/healthz` | 探活，免认证 |

提交任务的请求体就是下发给 daemon 的任务本身，常用字段：

```sh
# 下载文件
curl -X POST http://127.0.0.1:8080/api/tasks \
  -H "Authorization: Bearer $FTD_WORKER_TOKEN" \
  -d '{"type":"url","url":"https://example.com/movie.mp4","filename":"movie.mp4"}'

# 拉 docker 镜像导出 tar
curl -X POST http://127.0.0.1:8080/api/tasks \
  -H "Authorization: Bearer $FTD_WORKER_TOKEN" \
  -d '{"type":"docker","image":"nginx:1.27","platform":"linux/amd64"}'
```

`type` 留空按 `url` 处理；`task_id` 可以自己指定（同 id 重复提交只会跑一次，返回现状，
方便失败重试）；此外还接受 `headers`（仅 url 任务）、`content_type`、`max_bytes`、`key`。

轮询状态直到终态（`success` / `failed` / `canceled`）：

```sh
curl -H "Authorization: Bearer $FTD_WORKER_TOKEN" http://127.0.0.1:8080/api/tasks/direct-1a2b3c4d5e6f7890
```

```json
{
  "task_id": "direct-1a2b3c4d5e6f7890",
  "type": "url",
  "source": "https://example.com/movie.mp4",
  "status": "success",
  "stage": "upload",
  "transferred": 734003200,
  "total": 734003200,
  "url": "https://files.example.com/files/direct-1a2b3c4d5e6f7890/movie.mp4",
  "key": "files/direct-1a2b3c4d5e6f7890/movie.mp4",
  "size": 734003200,
  "elapsed_ms": 91234,
  "created_at": 1754620000000,
  "updated_at": 1754620091234
}
```

状态取值与网页端一致：`queued`（等并发额度）-> `running` -> `success` / `failed` / `canceled`。
`total` 为 0 表示总量未知（源站没给 `Content-Length`，或 docker pull 没输出字节数），
这时看 `detail`（例如「已拉取 3/7 层」）。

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
internal/httpapi/     直连模式：自己监听 HTTP 端口收任务，任务状态存内存
```

## 配置项

见 `config.example.yaml`，每项都有注释。环境变量统一用 `FTD_` 前缀，
优先级高于配置文件（见 `internal/config/config.go` 的 `applyEnv`）。

systemd 的 unit 文件由 `install.sh` 生成，要改（比如加代理环境变量、调整加固选项）
就直接改脚本里的 `install_unit`，别改生成出来的 `/etc/systemd/system/file_tunnel_daemon.service`
——下次重跑安装会被覆盖。
