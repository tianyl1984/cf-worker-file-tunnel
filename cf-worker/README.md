# cf-worker-file-tunnel

## Project Setup

```sh
bun install
```

### Compile and Hot-Reload for Development

```sh
bun run dev
```

### 关于对象存储

worker **没有** R2 binding，也不需要桶的任何凭据：下载地址由 daemon 上传完成后拼好回报，
worker 只是存下来展示，用户点击后直接从桶的公开域名下载。

建桶、开公开访问、申请 R2 API 令牌都属于 daemon 侧的部署工作，见 `file-tunnel-daemon/README.md`。
