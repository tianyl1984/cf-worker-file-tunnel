# file-tunnel-client（ftc）

file-tunnel 的命令行客户端：把搬运任务交给 daemon 的[直连接口](../file-tunnel-daemon/README.md#直连模式)，
盯着进度，搬完了**提醒一声**并给出下载地址。

适合写脚本、批量搬运，或者只是不想开网页。

```sh
$ ftc get https://example.com/movie.mp4
已提交 direct-1a2b3c4d5e6f7890（url）
来源: https://example.com/movie.mp4
上传中  62.4%  437.0 MB/700.0 MB
✔ 已完成  大小 700.0 MB  耗时 1m31s
https://files.example.com/files/direct-1a2b3c4d5e6f7890/movie.mp4
```

搬完会弹一条系统通知（mac 用 `osascript`，Linux 用 `notify-send`，都没有就响一声铃）——
大文件动辄十几分钟，人早切到别的窗口去了。

## 前置条件

daemon 那边要开着直连模式：

```yaml
# daemon 的 config.yaml
http:
  enabled: true
  addr: "127.0.0.1:8080"
```

客户端跟 daemon 不在同一台机器时，`addr` 要写成 `:8080` 并自己在前面挡一层
（防火墙或反向代理 + TLS）——token 是明文传的。

## 安装

```sh
cd file-tunnel-client
make install          # 装到 GOBIN（一般是 ~/go/bin），装完直接敲 ftc
# 或者
make build            # 只编译到 ./bin/ftc
```

要给别的机器用就交叉编译：`make build-linux` / `make build-darwin` / `make build-windows`。

## 配置

```sh
ftc init              # 生成配置模板（默认在用户配置目录）
ftc config            # 看当前生效的配置，顺手探活
```

配置是 JSON（客户端刻意不引第三方库，标准库里只有 JSON 解析器）：

| 字段 | 说明 |
| --- | --- |
| `server` | daemon 直连模式的地址，例如 `http://127.0.0.1:8080` |
| `token` | 接口令牌，**与 daemon 的 `worker.token`（`FTD_WORKER_TOKEN`）是同一个** |
| `timeout` | 单次 HTTP 请求超时，默认 `30s`。任务本身是异步的，这里只管一次调用 |
| `poll_interval` | 等待任务完成时的轮询间隔，默认 `2s` |
| `notify` | 结束时怎么提醒：`auto`（默认，能弹系统通知就弹，不能就响铃）/ `desktop` / `bell` / `off` |

查找顺序：`-config 参数` -> `FTC_CONFIG` -> `./file-tunnel-client.json` -> 用户配置目录
（mac 是 `~/Library/Application Support/`，Linux 是 `~/.config/`）。

也可以完全不写配置文件，全靠环境变量：`FTC_SERVER`、`FTC_TOKEN`、`FTC_NOTIFY`、
`FTC_TIMEOUT`、`FTC_POLL_INTERVAL`（优先级高于配置文件）。**token 走环境变量更安全**——
配置文件容易被顺手提交上去。

## 用法

```sh
ftc get <地址>          # 提交文件下载任务，默认盯到结束
ftc docker <镜像>       # 提交 docker 镜像任务
ftc status <任务ID>     # 查状态，加 -wait 盯到结束
ftc list                # 列出 daemon 上还留着的任务，加 -active 只看在跑的
ftc cancel <任务ID>     # 取消在途任务
ftc config              # 显示配置并探活
ftc init [路径]         # 生成配置模板
```

常用选项（选项写在地址前后都行）：

| 选项 | 作用 |
| --- | --- |
| `-no-wait` | 提交完就返回，不等结束 |
| `-name` | 指定文件名，默认由 daemon 推断 |
| `-header k=v` | 附加请求头（仅 `get`），可重复，用于带 Referer / Cookie 的源站 |
| `-platform` | 镜像架构（仅 `docker`），例如 `linux/amd64` |
| `-id` | 自己指定任务 ID，同 ID 重复提交只跑一次，可用来做重试幂等 |
| `-max-bytes` | 单文件大小上限，0 用 daemon 的默认配置 |
| `-json` | 以 JSON 输出，便于脚本处理 |
| `-config` | 指定配置文件 |

几个例子：

```sh
# 带 Referer 的源站
ftc get https://example.com/f.zip -header 'Referer=https://example.com/'

# 拉镜像，指定架构和文件名
ftc docker ghcr.io/org/app:v1 -platform linux/amd64 -name app-v1.tar

# 提交后不等，回头再看
ID=$(ftc get https://example.com/big.iso -no-wait)
ftc status "$ID" -wait

# 批量搬，逐个等完
while read -r url; do ftc get "$url"; done < urls.txt
```

**输出约定**：说明和进度走 stderr，stdout 只留一个能直接用的值——等到完成时是下载地址，
`-no-wait` 时是任务 ID。所以 `URL=$(ftc get ...)` 和 `curl -O "$(ftc get ...)"` 都能直接用。

**退出码**：`0` 成功；`1` 客户端或调用出错（配置不对、连不上、token 错、任务不存在）；
`2` 调用一切正常，但任务本身失败或被取消。

Ctrl-C 只结束本地等待，**不会**取消 daemon 上的任务——要取消得显式 `ftc cancel`。

## 目录结构

```
cmd/ftc/              命令行入口：子命令、参数解析、进度与结果显示
internal/client/      HTTP 接口封装（types.go 是与 daemon 的 JSON 契约）
internal/config/      配置加载：JSON 文件 + FTC_ 环境变量
internal/notify/      结束提醒：系统通知，弹不出来就响铃
```

## 约定

- **不引第三方库**。配置用 JSON、HTTP 用 `net/http`、提醒用 `os/exec`，标准库全够用；
  `go.mod` 里没有 `require` 段是有意为之。
- `internal/client/types.go` 是跨 module 的契约，对应 daemon 的 `internal/protocol.Task`
  与 `internal/httpapi.TaskState`。客户端是独立 module，import 不到 daemon 的 internal 包，
  只能照抄一份——**daemon 那边改了字段，这里要跟着改**，否则会静默丢字段。
- 注释和错误信息用中文，与仓库其余部分一致。
- 提交前跑 `make all`（fmt + vet + test + build）。
