# file-tunnel-uploader (`ftu`)

把一个本地文件上传到 cloudflare R2，打印出公开下载地址。就这一件事。

跟仓库里另外几块的关系：`file-tunnel-daemon` 是「取到本地 + 上传 + 回报 worker」的完整链路，
`ftu` 只截取了其中「上传」这一段——文件已经在手边了，不需要 worker，也不需要任务的概念。
配置文件格式与 daemon 完全一致，部署机上那份 `config.yaml` 直接拿来就能用。

## 安装

```sh
cd file-tunnel-uploader
make build          # 产物在 bin/ftu
make install        # 或装到 GOBIN，装完直接敲 ftu
make build-linux    # 交叉编译 linux/amd64
```

## 用法

```sh
ftu -config config.yaml [选项] <本地文件>
```

| 选项 | 说明 |
| --- | --- |
| `-config PATH` | 配置文件路径（YAML），留空则完全靠环境变量 |
| `-key KEY` | R2 对象键，默认 `<r2.key_prefix>/<文件名>` |
| `-name NAME` | 下载时保存的文件名（写进 `Content-Disposition`），默认取本地文件名 |
| `-content-type TYPE` | `Content-Type`，默认按扩展名推断 |
| `-quiet` | 不打印进度 |
| `-version` | 打印版本 |

例子：

```sh
# 最常见的用法
ftu -config config.yaml ./movie.mp4
# 上传 ./movie.mp4 (1.2 GiB) -> files/movie.mp4
#   1.2 GiB / 1.2 GiB  100.0%  18.6 MiB/s
# 完成，耗时 1m6.2s
# https://files.example.com/files/movie.mp4

# 自己指定对象键，并换一个下载时的文件名
ftu -config config.yaml -key backup/2026-08-12/db.sql.gz -name 数据库备份.sql.gz ./dump.sql.gz

# 脚本里取地址：说明与进度都走 stderr，stdout 只有下载地址这一行
URL=$(ftu -config config.yaml ./a.zip)
```

退出码：`0` 成功，`1` 出错（配置有问题、文件不存在、上传失败、被 Ctrl-C 打断）。

## 配置

见 `config.example.yaml`。只用到 `r2` 这一段，daemon 配置里的 `worker` / `download` /
`docker` / `http` 读到了会忽略，所以两边可以共用一份文件：

```sh
ftu -config /etc/file_tunnel_daemon/config.yaml ./a.zip
```

密钥不建议写进文件，用环境变量注入：

| 环境变量 | 对应配置 |
| --- | --- |
| `FTU_R2_ACCOUNT_ID` | `r2.account_id` |
| `FTU_R2_ENDPOINT` | `r2.endpoint` |
| `FTU_R2_BUCKET` | `r2.bucket` |
| `FTU_R2_ACCESS_KEY_ID` | `r2.access_key_id` |
| `FTU_R2_SECRET_ACCESS_KEY` | `r2.secret_access_key` |
| `FTU_R2_KEY_PREFIX` | `r2.key_prefix` |
| `FTU_R2_PUBLIC_BASE_URL` | `r2.public_base_url` |
| `FTU_R2_PART_SIZE` / `FTU_R2_CONCURRENCY` | 分片大小与并发数 |

每一项都同时认 daemon 的 `FTD_` 同名变量（`FTU_` 优先），部署机上已经注入过 daemon 那套密钥的话
不用再配一遍。

## 几个说明

- **对象键默认不带任何唯一前缀**（daemon 那边中间还夹了一层任务 ID）。同名文件传两次是直接覆盖，
  要区分就自己用 `-key`。
- **下载地址是拼出来的**：`r2.public_base_url` + `/` + 转义后的对象键，程序不去访问它做验证。
  所以桶必须开公开访问，地址才真的能下。
- `Content-Disposition: attachment` 在上传时就写到对象上——文件是直接从桶下载的，
  这个头事后没法补，不写浏览器会内联打开而不是保存。
- 大文件走分片上传，分片大小与并发数由 `r2.part_size` / `r2.concurrency` 控制。
  进度是「读出来准备发」的量，比实际发出去的略微超前，分片重试还会重复读，所以按文件大小做了截断。
- Ctrl-C 会中断上传，已经传上去的分片留在桶里（R2 侧的未完成分片交给桶的生命周期规则清理）。

## 已知的技术债

与 daemon 一样：`feature/s3/manager` 已被 AWS 标记 deprecated，官方替代 `feature/s3/transfermanager`
还是 v0.x，暂不迁移，IDE 里的提示可忽略。
