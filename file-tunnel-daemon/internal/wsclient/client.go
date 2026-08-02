// Package wsclient 维护 daemon 到 worker 的 WebSocket 长连接：
// 断线指数退避重连、定时心跳、收发消息串行化。
package wsclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/coder/websocket"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/config"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/protocol"
)

// readLimit 单条消息的最大字节数。指令都是小 JSON，1 MiB 足够且能挡住异常输入。
const readLimit = 1 << 20

// Handler 处理 worker 下发的消息。实现方不应阻塞太久，耗时工作要自己起 goroutine。
type Handler interface {
	// HandleMessage 处理一条 worker 下发的消息。返回错误只记日志，不会断开连接。
	HandleMessage(ctx context.Context, env *protocol.Envelope) error
	// OnConnected 在每次连接建立（并完成 hello）后调用。
	OnConnected(ctx context.Context)
	// OnDisconnected 在连接断开后调用，便于上层暂停或取消在途任务。
	OnDisconnected(err error)
}

// Client 是 worker 连接的客户端。零值不可用，请用 New 构造。
type Client struct {
	cfg    config.WorkerConfig
	daemon protocol.Hello
	log    *slog.Logger

	// outbound 待发送消息队列。发送统一由 writeLoop 串行执行，避免并发写连接。
	outbound chan *protocol.Envelope
	handler  Handler
}

// New 创建客户端。hello 是每次连接建立后上报的身份信息。
func New(cfg config.WorkerConfig, hello protocol.Hello, log *slog.Logger) *Client {
	return &Client{
		cfg:      cfg,
		daemon:   hello,
		log:      log,
		outbound: make(chan *protocol.Envelope, 64),
	}
}

// SetHandler 设置消息处理器，必须在 Run 之前调用。
func (c *Client) SetHandler(h Handler) {
	c.handler = h
}

// Send 把消息放入发送队列。队列满时丢弃并返回错误，不阻塞调用方。
func (c *Client) Send(env *protocol.Envelope) error {
	select {
	case c.outbound <- env:
		return nil
	default:
		return errors.New("发送队列已满，消息被丢弃")
	}
}

// SendPayload 是 Send 的便捷封装。
func (c *Client) SendPayload(msgType string, payload any) error {
	env, err := protocol.NewEnvelope("", msgType, payload)
	if err != nil {
		return err
	}
	return c.Send(env)
}

// Run 阻塞运行连接循环，直到 ctx 被取消。断线会自动重连。
func (c *Client) Run(ctx context.Context) error {
	if c.handler == nil {
		return errors.New("wsclient: handler 未设置")
	}
	delay := c.cfg.ReconnectMinDelay.Std()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		start := time.Now()
		err := c.connectOnce(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.handler.OnDisconnected(err)
		// 连接维持超过一分钟视为一次正常会话，退避从头开始。
		if time.Since(start) > time.Minute {
			delay = c.cfg.ReconnectMinDelay.Std()
		}
		c.log.Warn("连接断开，准备重连", "err", err, "delay", delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay *= 2
		if delay > c.cfg.ReconnectMaxDelay.Std() {
			delay = c.cfg.ReconnectMaxDelay.Std()
		}
	}
}

// connectOnce 建立一次连接并跑到断开为止。
func (c *Client) connectOnce(ctx context.Context) error {
	endpoint, err := c.endpoint()
	if err != nil {
		return err
	}

	dialCtx, cancelDial := context.WithTimeout(ctx, c.cfg.HandshakeTimeout.Std())
	defer cancelDial()
	conn, resp, err := websocket.Dial(dialCtx, endpoint, &websocket.DialOptions{
		HTTPHeader: http.Header{"User-Agent": []string{"file-tunnel-daemon"}},
	})
	if err != nil {
		if resp != nil {
			return fmt.Errorf("握手失败(HTTP %d): %w", resp.StatusCode, err)
		}
		return fmt.Errorf("握手失败: %w", err)
	}
	conn.SetReadLimit(readLimit)
	defer conn.CloseNow()

	// 连接级 ctx：任一读写协程出错都要让另一个退出。
	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	c.log.Info("已连接 worker", "url", redactURL(endpoint))
	if err := c.sendNow(connCtx, conn, protocol.TypeHello, c.daemon); err != nil {
		return fmt.Errorf("发送 hello: %w", err)
	}
	c.handler.OnConnected(connCtx)

	errCh := make(chan error, 2)
	go func() { errCh <- c.readLoop(connCtx, conn) }()
	go func() { errCh <- c.writeLoop(connCtx, conn) }()

	err = <-errCh
	cancel()
	<-errCh // 等另一个协程退出，避免它继续写已关闭的连接
	return err
}

// readLoop 持续读取消息并交给 handler。
func (c *Client) readLoop(ctx context.Context, conn *websocket.Conn) error {
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return fmt.Errorf("读取消息: %w", err)
		}
		var env protocol.Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			c.log.Warn("消息不是合法 JSON，已忽略", "err", err)
			continue
		}
		if err := c.handler.HandleMessage(ctx, &env); err != nil {
			c.log.Error("处理消息失败", "type", env.Type, "err", err)
		}
	}
}

// writeLoop 串行发送队列中的消息，并按固定间隔发心跳。
func (c *Client) writeLoop(ctx context.Context, conn *websocket.Conn) error {
	ticker := time.NewTicker(c.cfg.PingInterval.Std())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case env := <-c.outbound:
			if err := c.writeEnvelope(ctx, conn, env); err != nil {
				return err
			}
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, c.cfg.PingInterval.Std())
			err := conn.Ping(pingCtx)
			cancel()
			if err != nil {
				return fmt.Errorf("心跳失败: %w", err)
			}
		}
	}
}

// sendNow 绕过队列直接发送，仅用于握手阶段的 hello。
func (c *Client) sendNow(ctx context.Context, conn *websocket.Conn, msgType string, payload any) error {
	env, err := protocol.NewEnvelope("", msgType, payload)
	if err != nil {
		return err
	}
	return c.writeEnvelope(ctx, conn, env)
}

func (c *Client) writeEnvelope(ctx context.Context, conn *websocket.Conn, env *protocol.Envelope) error {
	data, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("序列化消息: %w", err)
	}
	writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := conn.Write(writeCtx, websocket.MessageText, data); err != nil {
		return fmt.Errorf("发送消息: %w", err)
	}
	return nil
}

// endpoint 在配置的 URL 上补齐 token 查询参数。
func (c *Client) endpoint() (string, error) {
	u, err := url.Parse(c.cfg.URL)
	if err != nil {
		return "", fmt.Errorf("worker.url 非法: %w", err)
	}
	q := u.Query()
	q.Set("token", c.cfg.Token)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// redactURL 打日志前抹掉 token。
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid url>"
	}
	q := u.Query()
	if q.Has("token") {
		q.Set("token", "***")
		u.RawQuery = q.Encode()
	}
	return u.String()
}
