// 刻意不引任何第三方库：配置用 JSON、HTTP 用 net/http、提醒用 os/exec，
// 标准库全都够用。go.mod 里没有 require 段是有意为之，别为了省几行代码破掉它。
module github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-client

go 1.26.3
