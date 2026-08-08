package client

// 本文件是与 daemon 直连接口的 JSON 契约，对应 daemon 侧的
// internal/protocol.Task 与 internal/httpapi.TaskState。
//
// 客户端是独立的 go module，没法 import daemon 的 internal 包，只能照抄一份。
// **daemon 那边改了字段，这里要跟着改**，否则会静默丢字段（JSON 解码不认识的键直接忽略）。

// Task 是提交给 daemon 的任务。
type Task struct {
	// TaskID 留空则由 daemon 生成。自己指定时，同 id 重复提交只会跑一次，可用来做重试幂等。
	TaskID string `json:"task_id,omitempty"`
	// Type url（默认）或 docker。
	Type string `json:"type,omitempty"`
	// URL 源文件地址，url 任务必填。
	URL string `json:"url,omitempty"`
	// Image 镜像引用，docker 任务必填。
	Image string `json:"image,omitempty"`
	// Platform docker 镜像架构，例如 linux/amd64。留空跟随 daemon 所在机器。
	Platform string `json:"platform,omitempty"`
	// Headers 下载时附加的请求头，仅 url 任务有效。
	Headers map[string]string `json:"headers,omitempty"`
	// Filename 建议的文件名，留空则由 daemon 推断。
	Filename string `json:"filename,omitempty"`
	// ContentType 期望的 MIME 类型，留空由 daemon 判断。
	ContentType string `json:"content_type,omitempty"`
	// MaxBytes 单文件大小上限，0 表示用 daemon 的默认配置。
	MaxBytes int64 `json:"max_bytes,omitempty"`
	// Key R2 对象键，留空由 daemon 生成。一般不用填。
	Key string `json:"key,omitempty"`
}

// 任务状态。与 daemon、网页端三处保持一致。
const (
	StatusQueued   = "queued"
	StatusRunning  = "running"
	StatusSuccess  = "success"
	StatusFailed   = "failed"
	StatusCanceled = "canceled"
)

// 任务阶段。
const (
	StageDownload = "download"
	StageUpload   = "upload"
	StagePull     = "pull"
	StageSave     = "save"
)

// TaskState 是 daemon 返回的任务快照。
type TaskState struct {
	TaskID string `json:"task_id"`
	Type   string `json:"type"`
	// Source url 任务是源地址，docker 任务是镜像引用。
	Source string `json:"source"`
	Status string `json:"status"`
	Stage  string `json:"stage,omitempty"`
	// Transferred/Total 当前阶段的字节进度。Total 为 0 表示总量未知，这时看 Detail。
	Transferred int64 `json:"transferred"`
	Total       int64 `json:"total"`
	// Detail 给人看的补充说明，例如「已拉取 3/7 层」。
	Detail string `json:"detail,omitempty"`
	// URL 成功后可直接下载的公开地址。
	URL         string `json:"url,omitempty"`
	Key         string `json:"key,omitempty"`
	Size        int64  `json:"size,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Error       string `json:"error,omitempty"`
	ElapsedMS   int64  `json:"elapsed_ms,omitempty"`
	// CreatedAt/UpdatedAt Unix 毫秒时间戳。
	CreatedAt int64 `json:"created_at"`
	UpdatedAt int64 `json:"updated_at"`
}

// Done 报告任务是否已到终态。
func (s *TaskState) Done() bool {
	return s.Status == StatusSuccess || s.Status == StatusFailed || s.Status == StatusCanceled
}
