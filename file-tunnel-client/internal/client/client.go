// Package client 封装 daemon 直连模式的 HTTP 接口。
//
// 只用标准库。所有方法都接受 ctx，超时由调用方通过 ctx 或 Client.HTTP 控制。
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// maxErrorBody 读错误响应体的上限，防止 daemon 前面挡了个反代返回一大坨 HTML。
const maxErrorBody = 8 << 10

// Client 是 daemon 直连接口的客户端。零值不可用，请用 New 构造。
type Client struct {
	base  string
	token string
	// http 调 daemon 的接口，带总超时——这些都是小请求，卡住就是出问题了。
	http *http.Client
	// file 从桶里下文件，只限响应头超时：大文件传几十分钟很正常，不能有总超时。
	file *http.Client
}

// New 创建客户端。server 是 daemon 的地址，例如 http://127.0.0.1:8080。
func New(server, token string, timeout time.Duration) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(server), "/")
	if base == "" {
		return nil, errors.New("server 未配置")
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("server 地址非法: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("server 必须是 http/https 开头的完整地址，当前是 %q", server)
	}
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("token 未配置")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = timeout
	return &Client{
		base:  base,
		token: token,
		http:  &http.Client{Timeout: timeout},
		file:  &http.Client{Transport: tr},
	}, nil
}

// APIError 是 daemon 返回的非 2xx 响应。
type APIError struct {
	// StatusCode HTTP 状态码，调用方可据此区分 401（token 不对）、404（任务不存在）等。
	StatusCode int
	// Message daemon 响应体里的 error 字段，取不到时是原始响应文本。
	Message string
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("daemon 返回 HTTP %d", e.StatusCode)
	}
	return fmt.Sprintf("daemon 返回 HTTP %d: %s", e.StatusCode, e.Message)
}

// NotFound 报告错误是不是「任务不存在」。
func NotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// Unauthorized 报告错误是不是「token 不对」。
func Unauthorized(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized
}

// Submit 提交一个任务，返回受理后的初始快照。
func (c *Client) Submit(ctx context.Context, t *Task) (*TaskState, error) {
	var state TaskState
	if err := c.do(ctx, http.MethodPost, "/api/tasks", t, &state); err != nil {
		return nil, err
	}
	return &state, nil
}

// Get 查询单个任务。任务不存在时返回的错误满足 NotFound。
func (c *Client) Get(ctx context.Context, taskID string) (*TaskState, error) {
	var state TaskState
	if err := c.do(ctx, http.MethodGet, "/api/tasks/"+url.PathEscape(taskID), nil, &state); err != nil {
		return nil, err
	}
	return &state, nil
}

// List 列出 daemon 上还留着的任务，按创建时间倒序。
func (c *Client) List(ctx context.Context) ([]TaskState, error) {
	var resp struct {
		List []TaskState `json:"list"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/tasks", nil, &resp); err != nil {
		return nil, err
	}
	return resp.List, nil
}

// Cancel 取消一个在途任务。任务已结束时 daemon 返回 409。
func (c *Client) Cancel(ctx context.Context, taskID string) (*TaskState, error) {
	var state TaskState
	if err := c.do(ctx, http.MethodPost, "/api/tasks/"+url.PathEscape(taskID)+"/cancel", nil, &state); err != nil {
		return nil, err
	}
	return &state, nil
}

// Health 探活，用来确认地址和 daemon 是否可达（这个接口不校验 token）。
func (c *Client) Health(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, "/healthz", nil, nil)
}

// Wait 轮询任务直到进入终态。每拿到一次状态就回调一次 onUpdate（可为 nil），
// 由调用方决定怎么显示进度。ctx 取消时立即返回，**不会**取消 daemon 上的任务。
func (c *Client) Wait(ctx context.Context, taskID string, interval time.Duration, onUpdate func(*TaskState)) (*TaskState, error) {
	if interval <= 0 {
		interval = time.Second
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}

		state, err := c.Get(ctx, taskID)
		if err != nil {
			return nil, err
		}
		if onUpdate != nil {
			onUpdate(state)
		}
		if state.Done() {
			return state, nil
		}
		timer.Reset(interval)
	}
}

// do 发一次请求。body 非 nil 时按 JSON 编码，out 非 nil 时解码响应体。
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("序列化请求: %w", err)
		}
		reader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return fmt.Errorf("构造请求: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("请求 daemon(%s): %w", c.base+path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &APIError{StatusCode: resp.StatusCode, Message: errorMessage(resp.Body)}
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("解析响应: %w", err)
	}
	return nil
}

// errorMessage 从错误响应里取出 error 字段，取不到就把原始文本还回去。
func errorMessage(body io.Reader) string {
	raw, err := io.ReadAll(io.LimitReader(body, maxErrorBody))
	if err != nil || len(raw) == 0 {
		return ""
	}
	var payload struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &payload) == nil && payload.Error != "" {
		return payload.Error
	}
	return strings.TrimSpace(string(raw))
}
