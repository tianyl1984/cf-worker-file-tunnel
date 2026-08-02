// Package protocol 定义 worker 与 daemon 之间 WebSocket 通道上的消息格式。
//
// 通道：daemon 主动连接 wss://<worker-host>/api/daemon/ws?token=<api-token>，
// worker 侧由 Durable Object 持有连接并实时下发指令。
// 所有消息都是 JSON 编码的 Envelope。
package protocol

import "encoding/json"

// 消息类型。前缀含义：C2S 由 daemon 发往 worker，S2C 由 worker 下发给 daemon。
const (
	// TypeHello C2S：连接建立后的第一条消息，上报 daemon 身份与能力。
	TypeHello = "hello"
	// TypeWelcome S2C：worker 对 hello 的确认。
	TypeWelcome = "welcome"
	// TypeTask S2C：下发一个下载并转存任务。
	TypeTask = "task"
	// TypeCancel S2C：取消一个正在执行的任务。
	TypeCancel = "cancel"
	// TypeProgress C2S：任务进度上报。
	TypeProgress = "progress"
	// TypeResult C2S：任务终态上报（成功或失败）。
	TypeResult = "result"
)

// 任务类型。决定 daemon 用哪种方式把内容弄到本地，之后的上传与回报是共用的。
const (
	// TypeTaskURL 从 http/https 地址下载文件。Task.Type 为空时按这个处理。
	TypeTaskURL = "url"
	// TypeTaskDocker 用 docker pull 拉取镜像，再 docker save 导出成 tar。
	TypeTaskDocker = "docker"
)

// 任务执行阶段。
const (
	StageDownload = "download"
	StageUpload   = "upload"
	// StagePull docker pull 阶段。
	StagePull = "pull"
	// StageSave docker save 导出 tar 阶段。
	StageSave = "save"
)

// daemon 能力标识，随 hello 上报，worker 据此决定把哪类任务派给哪个 daemon。
// 没上报能力的老版本 daemon 按「只支持 url」处理。
const (
	CapURL    = "url"
	CapDocker = "docker"
)

// Envelope 是所有消息的统一外壳。
type Envelope struct {
	// ID 消息唯一标识，回报类消息可用它关联请求。
	ID string `json:"id,omitempty"`
	// Type 见上面的 Type* 常量。
	Type string `json:"type"`
	// Payload 具体内容，按 Type 反序列化为对应的结构体。
	Payload json.RawMessage `json:"payload,omitempty"`
}

// Hello daemon 上线时的自我介绍。
type Hello struct {
	DaemonID string `json:"daemon_id"`
	Version  string `json:"version"`
	// MaxConcurrency daemon 当前允许的最大并发任务数，worker 可据此限流。
	MaxConcurrency int `json:"max_concurrency"`
	// Capabilities 本实例支持的任务类型，见 Cap* 常量。
	Capabilities []string `json:"capabilities,omitempty"`
}

// Welcome worker 对 hello 的确认。
type Welcome struct {
	// ServerTime worker 侧的 Unix 秒级时间戳。
	ServerTime int64 `json:"server_time"`
}

// Task 一个转存到 R2 的任务。内容来源由 Type 决定。
type Task struct {
	// TaskID 任务唯一标识，回报时原样带回。
	TaskID string `json:"task_id"`
	// Type 任务类型，见 TypeTask* 常量。为空按 TypeTaskURL 处理（兼容旧 worker）。
	Type string `json:"type,omitempty"`
	// URL 待下载的源地址，Type 为 url 时必填。
	URL string `json:"url,omitempty"`
	// Image 待拉取的 docker 镜像引用，例如 nginx:1.27。Type 为 docker 时必填。
	Image string `json:"image,omitempty"`
	// Platform docker pull 的 --platform，例如 linux/amd64。为空则跟随宿主机。
	Platform string `json:"platform,omitempty"`
	// Headers 下载时附加的请求头，例如 Referer、Cookie、Authorization。仅 url 任务有效。
	Headers map[string]string `json:"headers,omitempty"`
	// Key R2 中的对象键。为空时由 daemon 按 <前缀>/<task_id>/<文件名> 生成。
	Key string `json:"key,omitempty"`
	// Filename 建议的文件名，用于生成 Key 和 Content-Disposition。为空时从 URL 推断。
	Filename string `json:"filename,omitempty"`
	// ContentType 期望的 MIME 类型。为空时取源站响应头，再退化为按扩展名推断。
	ContentType string `json:"content_type,omitempty"`
	// MaxBytes 单个文件大小上限，0 表示用 daemon 的默认配置。
	MaxBytes int64 `json:"max_bytes,omitempty"`
}

// Progress 任务进度，daemon 按固定间隔上报，worker 可选择忽略。
type Progress struct {
	TaskID string `json:"task_id"`
	// Stage 见 Stage* 常量。
	Stage string `json:"stage"`
	// Transferred 已传输字节数。
	Transferred int64 `json:"transferred"`
	// Total 总字节数，源站未返回 Content-Length 时为 0。
	Total int64 `json:"total"`
	// Detail 给人看的补充说明，例如「已拉取 3/7 层」。可为空。
	// docker pull 的输出不一定带字节数，这时只能靠它让用户看出还在动。
	Detail string `json:"detail,omitempty"`
}

// Result 任务终态。无论成功失败都必须上报一次。
type Result struct {
	TaskID string `json:"task_id"`
	OK     bool   `json:"ok"`
	// URL 成功时为可直接下载的公开地址，由 daemon 用 r2.public_base_url 拼出来。
	// worker 只是把它存下来展示给用户，自己不访问对象存储。
	URL string `json:"url,omitempty"`
	// Key R2 中的对象键。worker 用不到，回报出来是为了排查问题和后续清理。
	Key         string `json:"key,omitempty"`
	Size        int64  `json:"size,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	// Error 失败原因，OK 为 false 时必填。
	Error string `json:"error,omitempty"`
	// ElapsedMS 任务耗时（毫秒）。
	ElapsedMS int64 `json:"elapsed_ms,omitempty"`
}

// Cancel 取消一个正在执行的任务。
type Cancel struct {
	TaskID string `json:"task_id"`
}

// Kind 返回归一化后的任务类型：空值当作 url。
func (t *Task) Kind() string {
	if t.Type == "" {
		return TypeTaskURL
	}
	return t.Type
}

// NewEnvelope 把 payload 序列化后包成 Envelope。
func NewEnvelope(id, msgType string, payload any) (*Envelope, error) {
	env := &Envelope{ID: id, Type: msgType}
	if payload == nil {
		return env, nil
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	env.Payload = raw
	return env, nil
}

// DecodePayload 把 Envelope 的 payload 反序列化到 v。
func (e *Envelope) DecodePayload(v any) error {
	if len(e.Payload) == 0 {
		return nil
	}
	return json.Unmarshal(e.Payload, v)
}
