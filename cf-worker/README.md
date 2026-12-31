# cf-worker-file-tunnel

## Project Setup

```sh
bun install
```

### Compile and Hot-Reload for Development

```sh
bun run dev
```

### 脚本提交和查询任务

所有 Worker API 都支持 `Authorization: Bearer <token>`，也兼容 `?token=xxx`。两种方式
共用 KV `authdata` 的 `api-token`，多个值用英文逗号分隔。同时传入时优先使用 Bearer。
网页登录仍使用 Cookie。

设置 `HOST` 为 Worker 地址，`TOKEN` 为其中一个令牌。以下示例使用 `curl` 和 `jq`。

```sh
# 提交任务，保存返回的 ID
TASK_ID=$(curl -fsS "$HOST/api/taskSubmit" \
  -H "Authorization: Bearer $TOKEN" \
  --json '{"type":"url","url":"https://example.com/file.zip"}' |
  jq -er '.task.id // error(.error | tostring)')

# 可以重复查询同一个 ID，无需再提交任务
curl -fsS "$HOST/api/taskGet" \
  -H "Authorization: Bearer $TOKEN" \
  --json "{\"taskId\":\"$TASK_ID\"}" |
  jq 'if .error then error(.error | tostring) else .task | {id,status,transferred,total,downloadUrl,error} end'
```

`POST /api/taskGet` 接收 `{"taskId":"..."}`，也支持 `{"id":"..."}`。返回的 `task`
字段与列表中的任务结构相同，按 ID 查询不受列表条数限制。

- 当 `task.status` 为 `queued`、`dispatched` 或 `running` 时，稍后再次查询。
- 当状态为 `success` 时，直接用 `task.downloadUrl` 下载，无需向下载域名发送 Token。
- 当状态为 `failed` 或 `canceled` 时，停止轮询。失败原因见 `task.error`。
- 缺少 ID 或找不到任务时，响应顶层有 `error` 字段。未通过鉴权时返回 `error: 302`。

### 查询全部任务

`POST /api/taskList` 按创建时间从新到旧返回所有状态的任务，同一毫秒内按 ID 倒序。
每页默认 50 条，最多 200 条。首个请求发送 `{"limit":200}`，读取响应中的 `list`。
若 `nextCursor` 非空，将其原样作为下一次请求的 `cursor`，例如
`{"limit":200,"cursor":"<上次返回的 nextCursor>"}`。返回空字符串表示已读完。
翻页期间新增的较新任务可从第一页重新查询。Gearbox 用户可直接运行 `gearbox tunnel --list` 自动翻页。

本地 `bun run dev` 会跳过鉴权。运行 `bun run test` 可构建 Worker 并使用 Wrangler 的本地
KV、Durable Object 和模拟 daemon 验证接口。

### 关于对象存储

worker **没有** R2 binding，也不需要桶的任何凭据：下载地址由 daemon 上传完成后拼好回报，
worker 只是存下来展示，用户点击后直接从桶的公开域名下载。

建桶、开公开访问、申请 R2 API 令牌都属于 daemon 侧的部署工作，见 `file-tunnel-daemon/README.md`。
