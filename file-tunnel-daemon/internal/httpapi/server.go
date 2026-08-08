// Package httpapi 实现 daemon 的「直连模式」：daemon 自己监听一个 HTTP 端口，
// 直接受理任务，不经过 cloudflare worker。
//
// 用途是把 daemon 当成一个可以脚本调用的搬运服务：提交任务拿到 task_id，
// 轮询状态，成功后拿到 R2 的公开下载地址。
//
// 与 worker 模式的关系：
//   - 两种模式共用同一个 task.Runner，因此也共用 download.max_concurrency 的并发额度；
//   - 直连提交的任务把进度与终态回报到本包的内存任务表，不会发给 worker，
//     worker 侧的任务列表里看不到它们；
//   - 认证复用 worker.token（KV 里的 api-token），不额外配密钥；
//   - 任务状态只在内存里，进程重启就没了——已经传完的文件还在桶里，但状态查不到了。
package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/config"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/protocol"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/task"
)

// maxBodyBytes 请求体上限。提交的都是小 JSON，1 MiB 足够且能挡住异常输入。
const maxBodyBytes = 1 << 20

// Submitter 是任务执行器，由 task.Runner 实现。
type Submitter interface {
	// Submit 受理一个任务。返回错误表示参数不合法，任务没被受理。
	Submit(t *protocol.Task, sink task.Sender) error
	// Cancel 取消一个在途任务，不存在时忽略。
	Cancel(taskID string)
}

// Server 是直连模式的 HTTP 服务。零值不可用，请用 New 构造。
type Server struct {
	cfg    config.HTTPConfig
	token  string
	runner Submitter
	store  *Store
	log    *slog.Logger

	srv  *http.Server
	done chan struct{}
}

// New 创建服务。token 用于接口认证，与连接 worker 用的是同一个。
func New(cfg config.HTTPConfig, token string, runner Submitter, log *slog.Logger) *Server {
	return &Server{
		cfg:    cfg,
		token:  token,
		runner: runner,
		store:  NewStore(cfg.TaskTTL.Std()),
		log:    log,
		done:   make(chan struct{}),
	}
}

// Start 绑定端口并在后台开始服务。端口占不上会立即返回错误——
// 配置错了就该在启动时炸出来，而不是悄悄少一种入口。
func (s *Server) Start() error {
	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("直连模式监听 %s: %w", s.cfg.Addr, err)
	}
	s.srv = &http.Server{
		Handler:           s.routes(),
		ReadHeaderTimeout: s.cfg.ReadHeaderTimeout.Std(),
	}
	s.log.Info("直连模式已开启", "addr", ln.Addr().String())
	go func() {
		defer close(s.done)
		if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Error("直连模式服务异常退出", "err", err)
		}
	}()
	return nil
}

// Shutdown 停止接收新请求并等待在途请求结束。
// 已经受理的搬运任务不受影响——它们跑在 runner 里，由 runner 自己的 Shutdown 收尾。
func (s *Server) Shutdown(ctx context.Context) error {
	if s.srv == nil {
		return nil
	}
	err := s.srv.Shutdown(ctx)
	<-s.done
	return err
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	// 探活不校验 token，方便挂在负载均衡/监控上
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /api/tasks", s.auth(s.handleCreate))
	mux.HandleFunc("GET /api/tasks", s.auth(s.handleList))
	mux.HandleFunc("GET /api/tasks/{id}", s.auth(s.handleGet))
	mux.HandleFunc("POST /api/tasks/{id}/cancel", s.auth(s.handleCancel))
	return mux
}

// auth 校验令牌。三种带法都认：Authorization: Bearer xxx、X-Ftd-Token 头、?token= 查询参数。
func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			s.log.Warn("认证失败", "path", r.URL.Path, "remote", r.RemoteAddr)
			writeError(w, http.StatusUnauthorized, "token 无效")
			return
		}
		next(w, r)
	}
}

func (s *Server) authorized(r *http.Request) bool {
	if s.token == "" {
		return false
	}
	// 定长比较，别让响应时间泄露 token 前缀
	return subtle.ConstantTimeCompare([]byte(requestToken(r)), []byte(s.token)) == 1
}

func requestToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); h != "" {
		if after, ok := strings.CutPrefix(h, "Bearer "); ok {
			return strings.TrimSpace(after)
		}
	}
	if h := r.Header.Get("X-Ftd-Token"); h != "" {
		return strings.TrimSpace(h)
	}
	return r.URL.Query().Get("token")
}

// handleCreate 受理一个搬运任务。请求体就是 protocol.Task 的 JSON，常用字段：
//
//	{"type":"url","url":"https://...","filename":"x.zip","headers":{"Referer":"..."}}
//	{"type":"docker","image":"nginx:1.27","platform":"linux/amd64"}
//
// task_id 可以由调用方指定（用来做幂等重试），留空则自动生成。
func (s *Server) handleCreate(w http.ResponseWriter, r *http.Request) {
	var t protocol.Task
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&t); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("请求体不是合法 JSON: %v", err))
		return
	}
	t.TaskID = strings.TrimSpace(t.TaskID)
	if t.TaskID == "" {
		id, err := newTaskID()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		t.TaskID = id
	}

	// 先登记再提交：runner 一受理就可能立刻回报进度，任务表里得先有这条记录
	state, created := s.store.Create(&t, time.Now())
	if !created {
		// 同一个 task_id 重复提交：直接把已有状态还回去，不再跑一遍
		writeJSON(w, http.StatusOK, state)
		return
	}
	if err := s.runner.Submit(&t, s.store); err != nil {
		// 校验没过，任务压根没跑起来，把刚登记的记录撤掉：
		// 调用方拿到的是同步的 400，没必要在任务表里留一条查得到的失败记录，
		// 留着还会让改好参数后用同一个 task_id 重试变成「返回那条旧失败」
		s.store.Delete(t.TaskID)
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.log.Info("直连模式受理任务", "task_id", t.TaskID, "type", t.Kind(), "source", sourceOf(&t))

	state, _ = s.store.Get(t.TaskID)
	writeJSON(w, http.StatusAccepted, state)
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) {
	state, ok := s.store.Get(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "任务不存在（也可能是超过保留时长被清理，或 daemon 重启过）")
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"list": s.store.List(time.Now())})
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.store.Get(id); !ok {
		writeError(w, http.StatusNotFound, "任务不存在")
		return
	}
	if !s.store.MarkCanceled(id, time.Now()) {
		writeError(w, http.StatusConflict, "任务已结束，不能取消")
		return
	}
	s.runner.Cancel(id)
	state, _ := s.store.Get(id)
	writeJSON(w, http.StatusOK, state)
}

// newTaskID 生成任务 ID。加 direct- 前缀，和 worker 下发的任务区分开，
// 落到 R2 的对象键上也一眼能看出来源。
func newTaskID() (string, error) {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("生成 task_id: %w", err)
	}
	return "direct-" + hex.EncodeToString(buf[:]), nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
