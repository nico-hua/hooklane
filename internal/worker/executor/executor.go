// Package executor 在两个独立的数据库事务之间执行一次 Webhook 投递。
package executor

import (
	"context"
	"time"

	"github.com/nico-hua/hooklane/internal/delivery_attempts"
	"github.com/nico-hua/hooklane/internal/dispatcher"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
)

// WriteReserve 从任务的剩余时间中为结果事务留出的最少时间。
const WriteReserve = time.Second

// Sender 负责单次请求，返回可记录的脱敏摘要。
type Sender interface {
	Send(context.Context, dispatcher.Request) dispatcher.Result
}

// Executor 只执行已经领取的投递，不自行领取、重试或发布任务。
type Executor struct {
	deliveries *eventdeliveries.Service
	sender     Sender
}

// New 借用 Worker 管理的投递服务和共享 HTTP 客户端。
func New(deliveries *eventdeliveries.Service, sender Sender) *Executor {
	return &Executor{deliveries: deliveries, sender: sender}
}

// Execute 先提交尝试再发送。只要终态已持久化，即使对端返回失败也正常确认队列任务。
func (e *Executor) Execute(ctx context.Context, lease eventdeliveries.Lease) error {
	work := ctx
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		work, cancel = context.WithDeadline(ctx, deadline.Add(-WriteReserve))
		defer cancel()
	}
	if err := work.Err(); err != nil {
		return err
	}
	item, started, err := e.deliveries.StartExecution(work, lease)
	if err != nil || !started {
		return err
	}
	if err := work.Err(); err != nil {
		return err
	}
	response := e.sender.Send(work, dispatcher.Request{
		DeliveryID: lease.Delivery.ID, TargetURL: item.TargetURL,
		EventID: item.EventID, EventType: item.EventType, CreatedAt: item.CreatedAt, Data: item.Data,
	})
	// 父任务中断交给恢复流程。仅 HTTP 子请求超时仍有预算提交本次确定或未知的结果。
	if err := ctx.Err(); err != nil {
		return err
	}
	return e.deliveries.FinishExecution(ctx, lease, item.AttemptID, outcome(response))
}

// outcome 只将确定的 2xx 记为成功，发出请求后丢失响应时不能断言对方未处理。
func outcome(response dispatcher.Result) deliveryattempts.Result {
	result := deliveryattempts.Result{
		Status: "failed", HTTPStatusCode: response.StatusCode, Duration: response.Duration,
		ResponseBody: response.Body, ErrorMessage: response.ErrorKind,
	}
	switch {
	case response.Uncertain:
		result.Status = "unknown"
	case response.StatusCode >= 200 && response.StatusCode < 300 && response.ErrorKind == "":
		result.Status = "succeeded"
	case response.StatusCode > 599 || (response.StatusCode != 0 && response.StatusCode < 100):
		result.HTTPStatusCode = 0
		result.ErrorMessage = "invalid_response"
	}
	return result
}
