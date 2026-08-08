package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const testToken = "s3cr3t"

// newTestClient 起一个假 daemon，返回连它的客户端。
func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 每个请求都该带上令牌
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "token 无效"})
			return
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)

	cli, err := New(srv.URL, testToken, 5*time.Second)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return cli
}

func TestNewValidates(t *testing.T) {
	bad := []struct {
		name, server, token string
	}{
		{"地址为空", "", testToken},
		{"缺少协议", "127.0.0.1:8080", testToken},
		{"协议不对", "ftp://127.0.0.1", testToken},
		{"token 为空", "http://127.0.0.1:8080", ""},
	}
	for _, c := range bad {
		if _, err := New(c.server, c.token, time.Second); err == nil {
			t.Errorf("%s: 应当报错", c.name)
		}
	}
	// 末尾斜杠要被吃掉，否则拼出来的路径会有双斜杠
	cli, err := New("http://127.0.0.1:8080/", testToken, time.Second)
	if err != nil || cli.base != "http://127.0.0.1:8080" {
		t.Errorf("末尾斜杠没处理干净: base=%q err=%v", cli.base, err)
	}
}

func TestSubmit(t *testing.T) {
	var got Task
	cli := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/tasks" {
			t.Errorf("请求路径不对: %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatalf("解析请求体: %v", err)
		}
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(TaskState{TaskID: "direct-1", Status: StatusQueued})
	})

	state, err := cli.Submit(context.Background(), &Task{Type: "url", URL: "https://a.com/f.zip"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if got.URL != "https://a.com/f.zip" || got.Type != "url" {
		t.Errorf("提交的任务不对: %+v", got)
	}
	if state.TaskID != "direct-1" || state.Status != StatusQueued {
		t.Errorf("返回的快照不对: %+v", state)
	}
}

func TestGetAndErrors(t *testing.T) {
	cli := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tasks/known" {
			_ = json.NewEncoder(w).Encode(TaskState{TaskID: "known", Status: StatusSuccess, URL: "https://cdn/f.zip"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "任务不存在"})
	})

	state, err := cli.Get(context.Background(), "known")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if state.URL != "https://cdn/f.zip" || !state.Done() {
		t.Errorf("快照不对: %+v", state)
	}

	_, err = cli.Get(context.Background(), "missing")
	if !NotFound(err) {
		t.Errorf("应识别为 404, 得到 %v", err)
	}
	var apiErr *APIError
	if !asAPIError(err, &apiErr) || apiErr.Message != "任务不存在" {
		t.Errorf("错误信息没带出来: %v", err)
	}
}

func TestUnauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "token 无效"})
	}))
	defer srv.Close()

	cli, _ := New(srv.URL, "wrong", time.Second)
	if _, err := cli.List(context.Background()); !Unauthorized(err) {
		t.Errorf("应识别为 401, 得到 %v", err)
	}
}

func TestListAndCancel(t *testing.T) {
	cli := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/tasks":
			_ = json.NewEncoder(w).Encode(map[string]any{"list": []TaskState{{TaskID: "a"}, {TaskID: "b"}}})
		case r.URL.Path == "/api/tasks/a/cancel":
			_ = json.NewEncoder(w).Encode(TaskState{TaskID: "a", Status: StatusCanceled})
		default:
			t.Errorf("没料到的请求: %s", r.URL.Path)
		}
	})

	list, err := cli.List(context.Background())
	if err != nil || len(list) != 2 {
		t.Fatalf("List: %v %+v", err, list)
	}
	state, err := cli.Cancel(context.Background(), "a")
	if err != nil || state.Status != StatusCanceled {
		t.Fatalf("Cancel: %v %+v", err, state)
	}
}

func TestWait(t *testing.T) {
	var hits int
	cli := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		hits++
		state := TaskState{TaskID: "a", Status: StatusRunning, Stage: StageDownload, Transferred: int64(hits), Total: 3}
		if hits >= 3 {
			state = TaskState{TaskID: "a", Status: StatusSuccess, URL: "https://cdn/f.zip"}
		}
		_ = json.NewEncoder(w).Encode(state)
	})

	var updates int
	state, err := cli.Wait(context.Background(), "a", time.Millisecond, func(*TaskState) { updates++ })
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if state.Status != StatusSuccess {
		t.Errorf("应等到终态, 得到 %+v", state)
	}
	if updates != 3 {
		t.Errorf("每次拿到状态都应回调一次, 实际 %d 次", updates)
	}
}

func TestWaitRespectsContext(t *testing.T) {
	cli := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(TaskState{TaskID: "a", Status: StatusRunning})
	})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := cli.Wait(ctx, "a", 5*time.Millisecond, nil); err == nil {
		t.Error("ctx 到期后 Wait 应返回错误")
	}
}

// asAPIError 是 errors.As 的小包装，省得测试里到处写类型断言。
func asAPIError(err error, target **APIError) bool {
	e, ok := err.(*APIError)
	if ok {
		*target = e
	}
	return ok
}
