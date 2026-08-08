package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/config"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/protocol"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/task"
)

const testToken = "s3cr3t"

// fakeRunner 记录受理到的任务，不真的执行。
type fakeRunner struct {
	mu        sync.Mutex
	submitted []*protocol.Task
	canceled  []string
	// rejectAll 为 true 时模拟校验失败
	rejectAll bool
}

func (f *fakeRunner) Submit(t *protocol.Task, sink task.Sender) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rejectAll {
		return errors.New("url 为空")
	}
	f.submitted = append(f.submitted, t)
	return nil
}

func (f *fakeRunner) Cancel(taskID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.canceled = append(f.canceled, taskID)
}

func newTestServer(runner Submitter) *Server {
	cfg := config.HTTPConfig{Addr: "127.0.0.1:0", TaskTTL: config.Duration(time.Hour)}
	return New(cfg, testToken, runner, slog.New(slog.DiscardHandler))
}

// do 发一个带 token 的请求，返回状态码与解析后的响应体。
func do(t *testing.T, s *Server, method, path, body string) (int, map[string]any) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	req.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, req)

	var parsed map[string]any
	if w.Body.Len() > 0 {
		if err := json.NewDecoder(bytes.NewReader(w.Body.Bytes())).Decode(&parsed); err != nil {
			t.Fatalf("响应不是合法 JSON: %v (body=%s)", err, w.Body.String())
		}
	}
	return w.Code, parsed
}

func TestAuth(t *testing.T) {
	s := newTestServer(&fakeRunner{})

	cases := []struct {
		name   string
		set    func(*http.Request)
		status int
	}{
		{"没带 token", func(*http.Request) {}, http.StatusUnauthorized},
		{"token 不对", func(r *http.Request) { r.Header.Set("Authorization", "Bearer nope") }, http.StatusUnauthorized},
		{"Bearer", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+testToken) }, http.StatusOK},
		{"X-Ftd-Token", func(r *http.Request) { r.Header.Set("X-Ftd-Token", testToken) }, http.StatusOK},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
		c.set(req)
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, req)
		if w.Code != c.status {
			t.Errorf("%s: 状态码 %d, 期望 %d", c.name, w.Code, c.status)
		}
	}

	// 查询参数形式（daemon 连 worker 也是这么带的）
	req := httptest.NewRequest(http.MethodGet, "/api/tasks?token="+testToken, nil)
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("?token= 应通过, 得到 %d", w.Code)
	}

	// 探活不需要 token
	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w = httptest.NewRecorder()
	s.routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("/healthz 应免认证, 得到 %d", w.Code)
	}
}

func TestCreateAndQuery(t *testing.T) {
	runner := &fakeRunner{}
	s := newTestServer(runner)

	code, body := do(t, s, http.MethodPost, "/api/tasks", `{"url":"https://a.com/f.zip"}`)
	if code != http.StatusAccepted {
		t.Fatalf("提交任务状态码 %d, 期望 202 (%v)", code, body)
	}
	id, _ := body["task_id"].(string)
	if !strings.HasPrefix(id, "direct-") {
		t.Fatalf("自动生成的 task_id 应带 direct- 前缀, 得到 %q", id)
	}
	if body["status"] != StatusQueued {
		t.Errorf("刚受理的任务状态应为 queued, 得到 %v", body["status"])
	}
	if len(runner.submitted) != 1 || runner.submitted[0].URL != "https://a.com/f.zip" {
		t.Fatalf("任务没有正确交给 runner: %+v", runner.submitted)
	}

	// runner 回报进度 -> 状态变成 running
	if err := s.store.SendPayload(protocol.TypeProgress, protocol.Progress{
		TaskID: id, Stage: protocol.StageDownload, Transferred: 50, Total: 100,
	}); err != nil {
		t.Fatalf("回报进度失败: %v", err)
	}
	code, body = do(t, s, http.MethodGet, "/api/tasks/"+id, "")
	if code != http.StatusOK || body["status"] != StatusRunning {
		t.Fatalf("查询状态 %d %v, 期望 200 running", code, body)
	}
	if body["transferred"] != float64(50) || body["total"] != float64(100) {
		t.Errorf("进度没落到任务表上: %v", body)
	}

	// runner 回报成功 -> 拿到下载地址
	if err := s.store.SendPayload(protocol.TypeResult, &protocol.Result{
		TaskID: id, OK: true, URL: "https://files.example.com/files/x/f.zip", Key: "files/x/f.zip", Size: 100,
	}); err != nil {
		t.Fatalf("回报结果失败: %v", err)
	}
	code, body = do(t, s, http.MethodGet, "/api/tasks/"+id, "")
	if code != http.StatusOK || body["status"] != StatusSuccess {
		t.Fatalf("查询状态 %d %v, 期望 200 success", code, body)
	}
	if body["url"] != "https://files.example.com/files/x/f.zip" {
		t.Errorf("下载地址不对: %v", body["url"])
	}

	// 列表里能看到它
	code, body = do(t, s, http.MethodGet, "/api/tasks", "")
	list, _ := body["list"].([]any)
	if code != http.StatusOK || len(list) != 1 {
		t.Fatalf("任务列表 %d %v", code, body)
	}
}

func TestCreateRejected(t *testing.T) {
	s := newTestServer(&fakeRunner{rejectAll: true})

	code, body := do(t, s, http.MethodPost, "/api/tasks", `{"url":""}`)
	if code != http.StatusBadRequest {
		t.Fatalf("校验不过应返回 400, 得到 %d (%v)", code, body)
	}
	// 没跑起来的任务不该留在任务表里
	if got := len(s.store.List(time.Now())); got != 0 {
		t.Errorf("被拒绝的任务不应留在任务表里, 还有 %d 条", got)
	}

	code, _ = do(t, s, http.MethodPost, "/api/tasks", `{not json`)
	if code != http.StatusBadRequest {
		t.Errorf("非法 JSON 应返回 400, 得到 %d", code)
	}
}

func TestCreateIdempotent(t *testing.T) {
	runner := &fakeRunner{}
	s := newTestServer(runner)

	code, _ := do(t, s, http.MethodPost, "/api/tasks", `{"task_id":"mine","url":"https://a.com/f.zip"}`)
	if code != http.StatusAccepted {
		t.Fatalf("首次提交状态码 %d", code)
	}
	code, body := do(t, s, http.MethodPost, "/api/tasks", `{"task_id":"mine","url":"https://a.com/f.zip"}`)
	if code != http.StatusOK {
		t.Fatalf("同 task_id 重复提交应返回 200 现状, 得到 %d", code)
	}
	if body["task_id"] != "mine" {
		t.Errorf("返回的 task_id 不对: %v", body["task_id"])
	}
	if len(runner.submitted) != 1 {
		t.Errorf("重复提交不应再跑一遍, runner 收到了 %d 次", len(runner.submitted))
	}
}

func TestCancel(t *testing.T) {
	runner := &fakeRunner{}
	s := newTestServer(runner)

	_, body := do(t, s, http.MethodPost, "/api/tasks", `{"url":"https://a.com/f.zip"}`)
	id := body["task_id"].(string)

	code, _ := do(t, s, http.MethodPost, "/api/tasks/"+id+"/cancel", "")
	if code != http.StatusOK {
		t.Fatalf("取消状态码 %d", code)
	}
	if len(runner.canceled) != 1 || runner.canceled[0] != id {
		t.Fatalf("runner 没收到取消: %v", runner.canceled)
	}

	// 被取消的任务，runner 回报的是普通失败，状态应落成 canceled 而不是 failed
	_ = s.store.SendPayload(protocol.TypeResult, &protocol.Result{TaskID: id, OK: false, Error: "context canceled"})
	_, body = do(t, s, http.MethodGet, "/api/tasks/"+id, "")
	if body["status"] != StatusCanceled {
		t.Errorf("状态应为 canceled, 得到 %v", body["status"])
	}

	// 终态之后不能再取消
	code, _ = do(t, s, http.MethodPost, "/api/tasks/"+id+"/cancel", "")
	if code != http.StatusConflict {
		t.Errorf("已结束的任务取消应返回 409, 得到 %d", code)
	}
}

func TestGetUnknown(t *testing.T) {
	s := newTestServer(&fakeRunner{})
	code, _ := do(t, s, http.MethodGet, "/api/tasks/nope", "")
	if code != http.StatusNotFound {
		t.Errorf("查不存在的任务应返回 404, 得到 %d", code)
	}
}
