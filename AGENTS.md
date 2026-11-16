## 项目是什么

一条「文件搬运通道」：用户在网页上提交一个搬运任务，部署在外网服务器上的守护进程把内容取到本地，
上传到 cloudflare R2，最终给用户一个可直接下载的地址。

解决的问题是：源站在国内不可达 / 限速 / 需要特殊网络环境，而 R2 的下载地址是全球可达的。

任务分两类（`type` 字段），区别只在「怎么把内容弄到本地」，上传与回报是共用的：

| type     | daemon 做什么                               | 产物                |
| -------- | ------------------------------------------- | ------------------- |
| `url`    | 从 http/https 地址下载                      | 源文件              |
| `docker` | `docker pull` 拉镜像，再 `docker save` 导出 | `<镜像>_<标签>.tar` |

## 四个部署单元

仓库是 monorepo，各部分独立部署、独立技术栈：

| 目录                    | 是什么                                                                      | 部署到               |
| ----------------------- | --------------------------------------------------------------------------- | -------------------- |
| `cf-worker/`            | Vue 3 前端 + cloudflare worker 后端，同一个 worker 里同时托管静态资源和 API | Cloudflare Workers   |
| `file-tunnel-daemon/`   | Go 守护进程，负责实际的下载与 R2 上传                                       | 自有外网服务器       |
| `file-tunnel-client/`   | Go 命令行客户端 `ftc`，直接调 daemon 的 HTTP 接口，不经过 worker            | 用户自己的机器       |
| `file-tunnel-uploader/` | Go 命令行工具 `ftu`，把一个本地文件传到 R2，不连 worker 也不连 daemon       | 任何手边有文件的机器 |

三个 Go 目录是**三个独立的 module**（各有 `go.mod`），互相引不到对方的 `internal` 包，
共用的结构只能各存一份（client 的消息结构、uploader 的 R2 上传逻辑，见各自的约定）。
根目录的 `go.work` 只是让编辑器同时认出它们，构建与测试都不依赖它。

### 数据流

```
浏览器 ──提交下载任务──> cf-worker (Worker)
                            │
                            │ WebSocket 长连接（Durable Object 持有），实时下发指令
                            ▼
                      file-tunnel-daemon（外网服务器）
                            │ 1. 从源站下载到本地临时文件
                            │ 2. 通过 S3 兼容接口直传 R2（不经过 worker）
                            │ 3. 把下载地址 + 大小回报给 worker
                            ▼
                      cf-worker 保存并展示地址 ──> 浏览器
                                                    │
                                                    └── 点击下载：直连 R2 公开域名
```

还有一条旁路（可选，默认关闭）：daemon 开着 `http.enabled` 时自己监听一个 HTTP 端口，
`ftc`（`file-tunnel-client/`）直接把任务提交给它，**完全不经过 worker**，
任务状态只存在 daemon 内存里，网页端看不到这些任务。

三个关键设计决定：

- **指令下发走 WebSocket 长连接**，daemon 主动连接 worker。服务器不需要暴露入站端口，
  worker 侧由 Durable Object 持有连接实现实时推送。
- **文件直传 R2，不经过 worker**。worker 有请求体大小和 CPU 时间限制，大文件走不通；
  daemon 用 S3 协议 + 分片上传，只把结果回报给 worker。
- **worker 完全不依赖对象存储**：没有 R2 binding，也没有桶的凭据。桶的地址与密钥只配在 daemon
  （`r2.public_base_url` 等），下载地址由 daemon 拼好随 `result` 回报，worker 只负责存和展示，
  用户下载时直连桶的公开域名，流量不过 worker。
  代价是桶必须开公开访问，且任务记录删掉后桶里的文件不会跟着删（交给 R2 生命周期规则）。

## 当前进度

主链路已经跑通：首页提交任务 -> worker 下发给 daemon -> daemon 取到本地并直传 R2 ->
进度实时回报 -> 完成后前端出现下载按钮，点击直接从 R2 公开域名下载。
两类任务（`url` / `docker`）都已打通。

- `cf-worker/`：鉴权、路由分发、KV 读写、daemon 长连接（`DaemonHub`）、任务提交/列表/取消/删除、
  按 daemon 能力分派任务。`server/dataUtil.js` 是从别的项目带过来的遗留文件，与本项目无关。
- `file-tunnel-daemon/`：连接、下载、docker 拉取导出、上传（含分片上传进度、下载地址生成）、
  任务编排、配置、测试都已完成。另外有一个可选的**直连模式**（`http.enabled`）：
  daemon 自己监听 HTTP 端口收任务，不经过 worker，给脚本调用用。
- `file-tunnel-client/`：命令行客户端 `ftc`，提交/查询/取消/等待完成/结束提醒都已完成。
- `file-tunnel-uploader/`：命令行工具 `ftu`，上传单个本地文件到 R2 并打印下载地址，已完成。
- 可以再做的：任务记录的定期清理（现在只能手动删）、下载失败的自动重试、R2 对象的过期策略。

## cf-worker

### 命令

```sh
cd cf-worker
bun install
bun run dev      # 本地开发，VITE_DEV_MODE=true 时鉴权直接放行
bun run preview  # 构建后用 wrangler 本地跑 worker
bun run deploy   # 构建并发布
```

### 结构与约定

- `server/index.js` 是 worker 入口。所有请求先过 `auth.checkAuth`，再按路径分发：
  `/api/xxx` 会去 `server/service.js` 里找名为 `xxx` 的导出函数并调用 `service[method](body, env, ctx)`。
  **新增接口 = 在 `service.js` 里加一个同名导出函数**，不需要改路由。
- 前端一律用 POST + JSON 调 `/api/*`（见 `src/api/index.js`），响应统一是 JSON。
  错误通过响应体里的 `error` 字段表达（302 跳转登录、404 接口不存在），不用 HTTP 状态码。
- 鉴权两条路（`server/auth.js`）：
  - 浏览器：cookie 里的 `uid` -> KV `authdata` 的 `login-user-<uid>`；没有则返回 `{error:302, location}` 让前端跳外部登录服务。
  - 程序调用（含 daemon）：URL 查询参数 `?token=xxx`，与 KV `authdata` 的 `api-token`（逗号分隔）比对。
- KV 绑定两个：`authdata`（登录态、token、auth_server 地址）、`data`（业务数据）。
  读写业务数据用 `util.getEnvData` / `util.saveEnvData`，它们自动做 JSON 序列化。
- daemon 长连接与任务状态都在 `server/daemonHub.js`：`DaemonHub` 这个 Durable Object 全局只有一个实例
  （`idFromName('hub')`），所有 daemon 都连它，**在线列表就是它当前持有的连接集合**，不另外存 KV。
  - `/api/daemon/ws` 是唯一不走 `service.js` 分发的 `/api` 路径（WebSocket 升级不是 JSON 接口），
    在 `index.js` 里显式转发给 hub。
  - 用的是 hibernation API（`ctx.acceptWebSocket`），空闲连接不产生 DO 计费时长；
    协议层 ping/pong 由 runtime 自动处理，不会唤醒 DO。**因此别在 DO 里存实例字段**，
    换出后就没了，每条连接的状态一律挂在 `serializeAttachment` 上。
  - `hello` 里的 `daemon_id` 是身份主键：同名 daemon 重连时会踢掉旧连接（close code 4000），
    避免断线残留导致在线列表出现重复。没握手的连接不计入在线。
  - `hello` 里的 `capabilities` 是 daemon 能接的任务类型（取值与任务 `type` 同名）。
    派活（`_pickDaemon`）和补发排队任务都按它过滤，指定了干不了这活的 daemon 会直接报错。
    老版本 daemon 不上报这个字段，按「只支持 url」处理，所以**新增任务类型时必须同时加能力标识**，
    否则会被派到接不住的实例上。
  - 改 DO 类名或新增 DO 时，`wrangler.jsonc` 的 `migrations` 要追加一条新 tag。
- **任务状态存在 DO 自带的 SQLite 里，不是 KV**（`tasks` 表，建表语句在 DaemonHub 构造函数里，
  必须保持幂等，因为换入时会重新执行）。原因：进度上报很频繁，KV 单键 1 次/秒的写限制扛不住；
  而且任务下发与回报本来就都经过这个 DO，状态放在这里天然串行，不会有并发写冲突。
  改表结构时注意线上已有数据：建表语句和 `_addMissingColumns` 的列定义**两边都要加**，
  前者管新建的实例，后者靠 `ALTER TABLE ... ADD COLUMN` 补线上已有的表。
  新加的列必须带 `DEFAULT`，否则老数据补不出值。
- 任务状态机：`queued`（没有可用 daemon，排队）-> `dispatched` -> `running` -> `success` / `failed`，
  非终态可转 `canceled`。已取消的任务不会被后到的 `progress` / 失败 `result` 拉回运行态。
  daemon 上线（`hello`）时会把 `queued` 的任务补发给它。
- **worker 里不要出现 R2 binding 或任何桶相关的配置**。`tasks.download_url` 存的是 daemon 回报的
  完整外部地址，前端直接拿它当 `<a href>`。想加「下载前鉴权」这类需求，也应该走 R2 的签名 URL
  由 daemon 生成，而不是让 worker 去代理文件流。
- `wrangler.jsonc` 的 `assets.run_worker_first` 列出了必须先进 worker 的路径。
  **新增非 `/api` 前缀的服务端路径时要同步加进这个数组**，否则会被静态资源处理掉。

## file-tunnel-daemon

### 命令

```sh
cd file-tunnel-daemon
make all          # fmt + vet + test + build
make build-linux  # 交叉编译 linux/amd64 用于部署
./bin/file_tunnel_daemon -config config.yaml

sudo ./install.sh # 部署机上：编译 + 装成 systemd 服务（详见 README）
```

### 结构

```
install.sh            部署机上的一键安装：编译 -> systemd 服务 -> 开机自启
cmd/daemon/           入口：加载配置、组装依赖、信号处理与优雅退出
internal/config/      配置结构、YAML + FTD_ 环境变量加载、校验
internal/protocol/    WebSocket 消息定义 —— worker 与 daemon 的共同契约
internal/wsclient/    长连接客户端：指数退避重连、心跳、收发串行化
internal/downloader/  下载到本地临时文件，带进度回调与大小上限
internal/docker/      调 docker CLI 拉镜像并导出 tar，解析 pull 输出换算进度
internal/uploader/    S3 兼容接口直传 R2，大文件分片
internal/task/        任务编排：并发控制、取消、取到本地 -> 上传 -> 回报
internal/httpapi/     直连模式：自己监听 HTTP 端口收任务，任务状态存内存
```

### 约定

- **`internal/protocol` 是跨语言契约**。改动这里的消息结构必须同步改 worker 侧的收发逻辑，
  两边都改完再提交。
- 日志用标准库 `log/slog`，不引第三方日志库。
- 配置里的时长字段用 `config.Duration`（不是 `time.Duration`），因为 yaml.v3 不认识 `"30s"` 这种写法；
  取值时调 `.Std()`。
- 密钥（worker token、R2 access key）只从 `FTD_` 环境变量读，不写进配置文件。
  日志里打 URL 前要过 `redactURL` 抹掉 token。
- 下载地址由 daemon 生成（`uploader.PublicURL` = `r2.public_base_url` + 转义后的对象键），
  随 `result` 的 `url` 字段回报。因为文件是直接从桶下载的，`Content-Disposition: attachment`
  必须在**上传时**就写到对象上，否则浏览器会内联打开而不是保存。
- 上传进度是「读出来准备发」的量（`uploader/progress.go` 包住文件统计 `ReadAt`），
  比实际发出去的略微超前，分片重试还会重复读，所以回调里按文件总大小做了截断。
  想换成精确值就得自己拆 multipart upload，不值当。回调来自多个分片 goroutine，
  runner 侧用 `throttler` 串行化并按 `download.progress_interval` 节流。
- 任务用的是自己的 `context.Background()` 派生 ctx，**不挂在连接 ctx 上**：
  断线时在途任务继续跑，回报消息留在发送队列里，重连后补发。
- `runner.fetch` 是两类任务的分叉点，往下（上传、回报、取消、并发控制）全部共用。
  **加新任务类型就是在这里加一个分支**，再补上 `validate` / `filenameOf` / 能力上报。
- **任务有两个入口，共用一个 `task.Runner`**：worker 长连接下发的走 `HandleMessage` -> `accept`，
  直连模式（`internal/httpapi`）走 `Runner.Submit`。区别只有两点：`accept` 校验失败是回报一条失败
  结果（worker 要靠它置终态），`Submit` 是直接返回错误让 HTTP 层回 400；`Submit` 传进来的 sink
  登记在 `runner.sinks` 里，这个任务的进度与终态就只发给它，不会跑到 worker 去。
  所以**新增回报类消息时要走 `r.sinkOf(taskID)`，别直接用 `r.send`**，否则直连任务的消息会漏给 worker。
  两个入口共用同一个信号量，`download.max_concurrency` 是全局额度。
- docker 走 CLI 而不是 Engine API：部署机上本来就有 docker，CLI 天然复用宿主机的登录凭据
  与代理设置。`Probe` 在启动时探测一次，用不了就不上报 docker 能力（而不是启动失败）。
- **docker pull 的进度只能报层数**。`internal/docker/progress.go` 解析非 TTY 下的逐行输出，
  但各版本给的信息不一样：老版本（classic image store）打带字节数的
  `<层>: Downloading [==>] 5MB/20MB`，docker 29 起默认的 containerd image store
  只打状态转换行、没有任何字节数（实测 29.4）。所以字节数是「有就用、没有就报 0」，
  层数才是两边都有的——层数走 `Progress.Detail`（「已拉取 3/7 层」），前端在 `total` 为 0 时显示它。
  改这里的正则务必拿真实输出验证，别只信老文档。
- `docker save` 阶段有真实的字节进度，分母取 `docker image inspect` 的镜像体积（各层解压后之和，
  与 tar 体积很接近但不完全相等），所以回调里用 `max(total, written)` 兜住超出的部分。
- 直连模式（`http.enabled`）是给脚本调用准备的第二个入口：`POST /api/tasks` 提交、
  `GET /api/tasks/{id}` 轮询、完成后从 `url` 字段拿下载地址。**认证复用 `worker.token`**，
  不另配密钥。它的任务状态只在内存里（`httpapi.Store`，兼作 `task.Sender`），进程重启就没了，
  worker 侧也看不到这些任务——两套任务列表互不相干，别指望在网页上管理直连任务。
  默认关闭，`addr` 默认只监听 `127.0.0.1`。
- 注释和错误信息用中文，与 `cf-worker` 侧保持一致。
- 二进制名统一是 `file_tunnel_daemon`（Makefile 的 `BIN_NAME`、`install.sh`、systemd unit 三处一致）。
- `install.sh` 生成的 unit 文件是**每次安装都重写**的，改部署行为要改脚本里的 `install_unit`，
  改服务器上那份会被下次安装覆盖。配置与密钥文件则相反：只在不存在时生成，绝不覆盖。
- 装完的临时目录指向 `/var/lib/file_tunnel_daemon/tmp` 而不是 `/tmp`：
  不少发行版的 `/tmp` 是 tmpfs（占内存），搬大文件会把机器撑爆。

### 已知的技术债

- `internal/uploader` 用的 `feature/s3/manager` 已被 AWS 标记 deprecated，
  官方替代 `feature/s3/transfermanager` 目前还是 v0.x，暂不迁移。IDE 里的 deprecated 提示可忽略。

## file-tunnel-client

命令行客户端 `ftc`，封装 daemon 直连模式的 HTTP 接口。

### 命令

```sh
cd file-tunnel-client
make all       # fmt + vet + test + build
make install   # 装到 GOBIN，装完直接敲 ftc
./bin/ftc get https://example.com/f.zip
```

### 结构

```
cmd/ftc/              入口：子命令分发、参数解析、进度与结果显示
internal/client/      HTTP 接口封装（types.go 是与 daemon 的 JSON 契约）
internal/config/      配置加载：JSON 文件 + FTC_ 环境变量
internal/notify/      结束提醒：系统通知，弹不出来就响铃
```

### 约定

- **不引任何第三方库**。配置用 JSON（不是 daemon 那边的 YAML，因为标准库只有 JSON 解析器）、
  HTTP 用 `net/http`、提醒用 `os/exec`。`go.mod` 里没有 `require` 段是有意为之，别为了省几行破掉它。
- `internal/client/types.go` 是**跨 module 的契约**，对应 daemon 的 `internal/protocol.Task`
  与 `internal/httpapi.TaskState`。client 是独立 module，import 不到 daemon 的 internal 包，
  只能照抄一份——**daemon 那边改了字段，这里要跟着改**，否则 JSON 解码会静默丢字段。
- 认证 token 与 daemon 的 `worker.token` 是同一个（daemon 直连接口就是拿它校验的）。
- **只有一个提交命令 `ftc get <目标>`，任务类型由 `taskTypeOf` 自动判断**：`http://` / `https://`
  开头的是 url 任务，其余一律当 docker 镜像。加新任务类型时改这里，别再拆出独立子命令。
- **`get` 默认走完全程**：搬到桶里之后接着把文件拉到本地（`client.Download`），
  这一步走桶的公开地址、**不带 token**。`-no-download` 关掉它。
  下载用的是 `Client.file` 而不是 `Client.http`——后者带 30s 总超时，大文件必被切断；
  前者只限响应头超时。先写 `.part` 再改名，失败/截断都会把半截文件删掉。
- **输出分流**：说明与进度走 stderr，stdout 只留一个能直接用的值（下到本地了是本地路径，
  `-no-download` 是下载地址，`-no-wait` 是任务 ID）。加输出时别破坏这条，`F=$(ftc get ...)` 靠它工作。
  `status` / `list` 是给人看的表格，脚本取值走 `-json`。
- 子命令的参数解析走 `parseArgs` 而不是直接 `fs.Parse`：标准库的 flag 碰到第一个位置参数就停，
  而 `ftc get <地址> -no-wait` 是最自然的写法，`parseArgs` 循环解析把两种顺序都兜住。
- 退出码：`0` 成功、`1` 客户端或调用出错、`2` 任务本身失败或被取消（`errTaskFailed`）。
- 提醒失败绝不影响主流程：`notify` 包里所有错误都吞掉，弹不出系统通知就退化成响铃。
- 注释和错误信息用中文，与仓库其余部分一致。

## file-tunnel-uploader

命令行工具 `ftu`：把一个本地文件传到 R2，打印出公开下载地址。文件已经在手边了，
所以既不连 worker 也不连 daemon，没有任务、没有下载、没有长连接。

### 命令

```sh
cd file-tunnel-uploader
make all       # fmt + vet + test + build
make install   # 装到 GOBIN，装完直接敲 ftu
./bin/ftu -config config.yaml ./movie.mp4
```

### 结构

```
cmd/ftu/              入口：参数解析、进度显示
internal/config/      配置加载：YAML（格式与 daemon 一致）+ FTU_/FTD_ 环境变量
internal/uploader/    S3 兼容接口直传 R2，大文件分片
```

### 约定

- **配置文件格式与 daemon 完全一致**，只读其中的 `r2` 段，其余（`worker` / `download` /
  `docker` / `http`）读到了忽略掉，所以部署机上那份 `config.yaml` 可以直接拿来用。
  **daemon 的 `R2Config` 改了字段，这里要跟着改**——两个 module 各存一份，没有编译期约束。
- `internal/uploader` 是从 daemon 的同名包抄过来的（独立 module 引不到对方的 `internal`）。
  上传逻辑、`Content-Disposition`、进度截断这些坑两边一模一样，**改了一边记得看另一边**。
  唯一的差别是 `BuildKey`：daemon 是 `<前缀>/<任务ID>/<文件名>`，ftu 没有任务的概念，
  是 `<前缀>/<文件名>`，同名文件传两次直接覆盖，要区分靠 `-key`。
- 环境变量每项都认两个名字：`FTU_` 是自己的，`FTD_` 与 daemon 同名（`FTU_` 优先）。
  部署机上已经为 daemon 注入过密钥的话，ftu 不用再配一遍。
- **输出分流**：说明与进度走 stderr，stdout 只有下载地址那一行，`URL=$(ftu ...)` 靠它工作。
- 注释和错误信息用中文，与仓库其余部分一致。

## 需要注意的坑

- **CI 只部署 worker**。`.github/workflows/build.yml` 用 `paths` 过滤，只有 `cf-worker/**` 变动才触发部署；
  三个 Go module（`file-tunnel-daemon` / `file-tunnel-client` / `file-tunnel-uploader`）目前都没有 CI。注意 `defaults.run.working-directory` 对 `uses:` 的 action 不生效，
  wrangler-action 必须单独写 `workingDirectory`。
- **CI 用 `bun install --frozen-lockfile`**，所以 `cf-worker/bun.lock` 必须跟 `package.json` 保持同步。
  改完依赖记得把更新后的 lockfile 一起提交，否则 CI 会直接失败。
- 提交前请确保动过的 Go module `make all` 通过
  （`file-tunnel-daemon` / `file-tunnel-client` / `file-tunnel-uploader`）。
