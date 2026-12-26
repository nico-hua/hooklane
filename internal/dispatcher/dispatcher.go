// Package dispatcher 负责一次受限的 Webhook HTTP 请求，不持有投递状态或重试策略。
package dispatcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Request 来自已持久化的事件与地址快照。SigningSecret 仅在发送期间用于计算签名，nil 表示历史无签名投递。
type Request struct {
	SigningSecret []byte          `json:"-"`
	EventID       string          `json:"id"`
	EventType     string          `json:"event_type"`
	CreatedAt     time.Time       `json:"created_at"`
	Data          json.RawMessage `json:"data"`
	DeliveryID    string          `json:"-"`
	TargetURL     string          `json:"-"`
}

// Result 只返回可持久化的摘要。未收到响应时状态码为零，无法确定对方是否收到时标记 Uncertain。
type Result struct {
	StatusCode   int
	Body         string
	ErrorKind    string
	Duration     time.Duration
	HTTPDuration time.Duration
	Uncertain    bool
}

// Dispatcher 在并发投递间复用客户端，各请求独立限制解析、连接及收发的总耗时。
type Dispatcher struct {
	client   *http.Client
	lookup   func(context.Context, string, string) ([]netip.Addr, error)
	timeout  time.Duration
	maxBytes int
}

// Send 按快照执行一次 POST，不记录业务数据、地址或底层错误原文。
func (d *Dispatcher) Send(ctx context.Context, input Request) (result Result) {
	started := time.Now()
	// 将地址核查、HTTP 通信和读取有限响应摘要的时间统一计入本次尝试。
	defer func() { result.Duration = time.Since(started) }()
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	if input.SigningSecret != nil && len(input.SigningSecret) != 32 {
		return Result{ErrorKind: "signing_secret_unavailable"}
	}
	input.CreatedAt = input.CreatedAt.UTC()
	body, err := json.Marshal(input)
	if err != nil || strings.ContainsAny(input.EventType, "\r\n\x00") {
		return Result{ErrorKind: "invalid_event"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, input.TargetURL, bytes.NewReader(body))
	if err != nil || strings.Contains(input.TargetURL, "#") {
		return Result{ErrorKind: "blocked_target"}
	}
	ip, err := d.resolve(ctx, req.URL)
	if err != nil {
		return failure(ctx, err, false)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Hooklane/1.0")
	req.Header.Set("X-Hooklane-Event-Id", input.EventID)
	req.Header.Set("X-Hooklane-Delivery-Id", input.DeliveryID)
	req.Header.Set("X-Hooklane-Event-Type", input.EventType)
	if input.SigningSecret != nil {
		timestamp := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("X-Hooklane-Timestamp", timestamp)
		req.Header.Set("X-Hooklane-Signature", signature(input.SigningSecret, input.DeliveryID, timestamp, body))
	}
	var written atomic.Bool
	trace := &httptrace.ClientTrace{
		// 一旦开始写出请求，就不能再把连接中断视为明确的连接失败。
		WroteHeaders: func() { written.Store(true) },
	}
	ctx = httptrace.WithClientTrace(context.WithValue(ctx, addressKey{}, ip), trace)
	httpStarted := time.Now()
	// 只计入发起 HTTP 调用至响应关闭的耗时，保留原有尝试总耗时用于持久化。
	defer func() { result.HTTPDuration = time.Since(httpStarted) }()
	resp, err := d.client.Do(req.WithContext(ctx))
	if err != nil {
		return failure(ctx, err, written.Load())
	}
	defer resp.Body.Close()
	result.StatusCode = resp.StatusCode
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		result.ErrorKind = "http_status"
	}
	// 协议升级后的响应体是双向连接，不再具有普通 HTTP 响应体的读取边界。
	if resp.StatusCode == http.StatusSwitchingProtocols {
		return result
	}
	// 状态码已经明确，摘要读取异常不改变投递结果。
	result.Body = summarize(resp.Body, d.maxBytes)
	return result
}

// failure 只暴露固定的错误类别，避免底层网络错误夹带密钥、完整 URL 或响应正文。
func failure(ctx context.Context, err error, written bool) Result {
	var networkError net.Error
	switch {
	case errors.Is(err, errBlocked):
		return Result{ErrorKind: "blocked_target"}
	case errors.Is(ctx.Err(), context.Canceled):
		return Result{ErrorKind: "canceled", Uncertain: written}
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
		errors.As(err, &networkError) && networkError.Timeout():
		return Result{ErrorKind: "timeout", Uncertain: written}
	case written:
		return Result{ErrorKind: "connection_lost", Uncertain: true}
	default:
		return Result{ErrorKind: "connection_failed"}
	}
}

// summarize 仅保留完整匹配的常用应答，未知内容和截断的前缀均可能含有凭据，统一替换为固定摘要。
func summarize(body io.Reader, limit int) string {
	if limit <= 0 {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(body, int64(limit)+1))
	if err != nil {
		return ""
	}
	if len(raw) > limit {
		const marker = "[truncated]"
		return marker[:min(limit, len(marker))]
	}
	text := strings.TrimSpace(string(raw))
	switch strings.ToLower(text) {
	case "", "ok", "accepted", "received", "success", "failed", "error", "bad request",
		`{"ok":true}`, `{"ok":false}`, `{"success":true}`, `{"success":false}`:
		return text
	}
	const marker = "[redacted]"
	return marker[:min(limit, len(marker))]
}
