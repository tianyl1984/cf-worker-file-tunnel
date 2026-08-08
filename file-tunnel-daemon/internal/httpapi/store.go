package httpapi

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/protocol"
)

// 直连模式的任务状态。取值与 worker 侧保持一致，方便两边的调用方复用同一套判断；
// 少了 dispatched——直连模式没有「派给谁」这一步。
const (
	StatusQueued   = "queued"
	StatusRunning  = "running"
	StatusSuccess  = "success"
	StatusFailed   = "failed"
	StatusCanceled = "canceled"
)

// TaskState 是一个任务对外的完整快照，也是查询接口的响应体。
type TaskState struct {
	TaskID string `json:"task_id"`
	Type   string `json:"type"`
	// Source 任务来源：url 任务是源地址，docker 任务是镜像引用。
	Source string `json:"source"`
	Status string `json:"status"`
	// Stage 当前阶段，见 protocol.Stage* 常量。
	Stage string `json:"stage,omitempty"`
	// Transferred/Total 当前阶段的字节进度。Total 为 0 表示总量未知
	// （源站没给 Content-Length，或 docker pull 的输出里没有字节数）。
	Transferred int64 `json:"transferred"`
	Total       int64 `json:"total"`
	// Detail 给人看的补充说明，例如「已拉取 3/7 层」。
	Detail string `json:"detail,omitempty"`
	// URL 成功后可直接下载的公开地址。
	URL         string `json:"url,omitempty"`
	Key         string `json:"key,omitempty"`
	Size        int64  `json:"size,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	// Error 失败原因，status 为 failed 时有值。
	Error     string `json:"error,omitempty"`
	ElapsedMS int64  `json:"elapsed_ms,omitempty"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

// entry 是 store 里的一条记录：对外快照 + 内部簿记。
type entry struct {
	state TaskState
	// canceled 标记这个任务是被主动取消的。任务被取消后 runner 回报的是一条
	// 普通失败结果（错误是 context canceled），靠它才能区分「取消」和「真失败」。
	canceled bool
	// finishedAt 进入终态的时间，用于 TTL 清理。
	finishedAt time.Time
}

// Store 是直连模式的任务表：内存里的一张 map，进程重启就没了。
//
// 它同时实现了 task.Sender——直连提交的任务把进度与终态回报到这里，
// 而不是发给 worker。
type Store struct {
	ttl time.Duration

	mu    sync.Mutex
	tasks map[string]*entry
}

// NewStore 创建任务表。ttl 是终态任务的保留时长，小于等于 0 表示不清理。
func NewStore(ttl time.Duration) *Store {
	return &Store{ttl: ttl, tasks: make(map[string]*entry)}
}

// Create 登记一个刚受理的任务。taskID 已存在时返回 false，调用方据此做幂等。
func (s *Store) Create(t *protocol.Task, now time.Time) (TaskState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked(now)

	if e, ok := s.tasks[t.TaskID]; ok {
		return e.state, false
	}
	e := &entry{state: TaskState{
		TaskID:    t.TaskID,
		Type:      t.Kind(),
		Source:    sourceOf(t),
		Status:    StatusQueued,
		CreatedAt: now.UnixMilli(),
		UpdatedAt: now.UnixMilli(),
	}}
	s.tasks[t.TaskID] = e
	return e.state, true
}

// Delete 删掉一条记录。只用于「登记后发现参数不合法」的回滚。
func (s *Store) Delete(taskID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tasks, taskID)
}

// Get 查一个任务。不存在（或已过 TTL 被清掉）时返回 false。
func (s *Store) Get(taskID string) (TaskState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.tasks[taskID]
	if !ok {
		return TaskState{}, false
	}
	return e.state, true
}

// List 返回所有任务，按创建时间倒序（新的在前）。
func (s *Store) List(now time.Time) []TaskState {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked(now)

	list := make([]TaskState, 0, len(s.tasks))
	for _, e := range s.tasks {
		list = append(list, e.state)
	}
	// 数量不大（终态的会按 TTL 清掉），直接插入排序，不引额外依赖
	for i := 1; i < len(list); i++ {
		for j := i; j > 0 && list[j].CreatedAt > list[j-1].CreatedAt; j-- {
			list[j], list[j-1] = list[j-1], list[j]
		}
	}
	return list
}

// MarkCanceled 标记任务已被取消。返回 false 表示任务不存在或已是终态。
func (s *Store) MarkCanceled(taskID string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.tasks[taskID]
	if !ok || isFinal(e.state.Status) {
		return false
	}
	// 真正的终态要等 runner 回报，这里只记标记；万一任务已经跑完、
	// 回报先一步到达，上面的终态判断会挡住，不会把状态改回去。
	e.canceled = true
	e.state.UpdatedAt = now.UnixMilli()
	return true
}

// SendPayload 实现 task.Sender：把 runner 的回报落到任务表上。
func (s *Store) SendPayload(msgType string, payload any) error {
	switch msgType {
	case protocol.TypeProgress:
		p, ok := asProgress(payload)
		if !ok {
			return fmt.Errorf("progress 载荷类型不对: %T", payload)
		}
		s.applyProgress(p, time.Now())
		return nil
	case protocol.TypeResult:
		res, ok := asResult(payload)
		if !ok {
			return fmt.Errorf("result 载荷类型不对: %T", payload)
		}
		s.applyResult(res, time.Now())
		return nil
	default:
		// 直连模式用不到别的消息类型，忽略即可
		return nil
	}
}

func (s *Store) applyProgress(p protocol.Progress, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.tasks[p.TaskID]
	if !ok || isFinal(e.state.Status) {
		return
	}
	e.state.Status = StatusRunning
	e.state.Stage = p.Stage
	e.state.Transferred = p.Transferred
	e.state.Total = p.Total
	e.state.Detail = p.Detail
	e.state.UpdatedAt = now.UnixMilli()
}

func (s *Store) applyResult(res protocol.Result, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.tasks[res.TaskID]
	if !ok || isFinal(e.state.Status) {
		return
	}
	switch {
	case res.OK:
		e.state.Status = StatusSuccess
		e.state.URL = res.URL
		e.state.Key = res.Key
		e.state.Size = res.Size
		e.state.ContentType = res.ContentType
		// 成功了就把进度补满，免得调用方看到 99%
		if res.Size > 0 {
			e.state.Transferred = res.Size
			e.state.Total = res.Size
		}
	case e.canceled:
		e.state.Status = StatusCanceled
	default:
		e.state.Status = StatusFailed
		e.state.Error = res.Error
	}
	e.state.ElapsedMS = res.ElapsedMS
	e.state.UpdatedAt = now.UnixMilli()
	e.finishedAt = now
}

// sweepLocked 清掉超过 TTL 的终态任务。调用方必须已持有锁。
func (s *Store) sweepLocked(now time.Time) {
	if s.ttl <= 0 {
		return
	}
	for id, e := range s.tasks {
		if !e.finishedAt.IsZero() && now.Sub(e.finishedAt) > s.ttl {
			delete(s.tasks, id)
		}
	}
}

func isFinal(status string) bool {
	return status == StatusSuccess || status == StatusFailed || status == StatusCanceled
}

// sourceOf 返回任务来源，只用于展示。
func sourceOf(t *protocol.Task) string {
	if t.Kind() == protocol.TypeTaskDocker {
		return strings.TrimSpace(t.Image)
	}
	return t.URL
}

// runner 回报时 progress 传值、result 传指针，两种都收一下，免得以后改了这边就静默失效。
func asProgress(payload any) (protocol.Progress, bool) {
	switch v := payload.(type) {
	case protocol.Progress:
		return v, true
	case *protocol.Progress:
		return *v, true
	default:
		return protocol.Progress{}, false
	}
}

func asResult(payload any) (protocol.Result, bool) {
	switch v := payload.(type) {
	case protocol.Result:
		return v, true
	case *protocol.Result:
		return *v, true
	default:
		return protocol.Result{}, false
	}
}
