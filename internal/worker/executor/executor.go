// Package executor 在两个独立的数据库事务之间执行一次 Webhook 投递。
package executor

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nico-hua/hooklane/internal/circuitbreaker"
	"github.com/nico-hua/hooklane/internal/concurrency"
	"github.com/nico-hua/hooklane/internal/delivery_attempts"
	"github.com/nico-hua/hooklane/internal/dispatcher"
	"github.com/nico-hua/hooklane/internal/endpoint_secrets"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/ratelimit"
)

// WriteReserve 从任务的剩余时间中为结果事务留出的最少时间。
const WriteReserve = time.Second

// Sender 负责单次请求，返回可记录的脱敏摘要。
type Sender interface {
	Send(context.Context, dispatcher.Request) dispatcher.Result
}

// Executor 只执行已经领取的投递，不自行领取、重试或发布任务。
type Executor struct {
	secrets    *endpointsecrets.Service
	deliveries *eventdeliveries.Service
	sender     Sender
	limiter    *ratelimit.Limiter
	breaker    *circuitbreaker.Breaker
	slots      *concurrency.Limiter
}

// New 借用 Worker 管理的投递服务、共享 HTTP 客户端、密钥服务和端点保护组件。
func New(deliveries *eventdeliveries.Service, sender Sender, secrets *endpointsecrets.Service, limiter *ratelimit.Limiter, breaker *circuitbreaker.Breaker, slots *concurrency.Limiter) *Executor {
	return &Executor{deliveries: deliveries, sender: sender, secrets: secrets, limiter: limiter, breaker: breaker, slots: slots}
}

// Execute 依次检查熔断、两级并发和端点限流。只有结果事务提交后才能上报样本，统计失败不能重做 HTTP 请求。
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
	endpoint := lease.Delivery.EndpointID
	var permit circuitbreaker.Permit
	if lease.CircuitBreakerEnabled {
		var err error
		permit, err = e.breaker.Allow(work, endpoint)
		if err != nil {
			return e.deliveries.DeferDelivery(ctx, lease, 0, eventdeliveries.BreakerUnavailable)
		}
		if !permit.Allowed() {
			reason := eventdeliveries.CircuitOpen
			if permit.ProbeBusy {
				reason = eventdeliveries.ProbeBusy
			}
			return e.deliveries.DeferDelivery(ctx, lease, permit.Wait, reason)
		}
		if permit.Probe() {
			// 未上报的探测及时归还。清理独立限时一秒，失败由租约兜底。
			defer func() {
				if err := e.breaker.Release(context.WithoutCancel(ctx), permit); err != nil {
					slog.WarnContext(ctx, "归还熔断探测资格失败", "endpoint_id", endpoint, "delivery_id", lease.Delivery.ID)
				}
			}()
		}
	}
	result, err := e.deliver(ctx, work, lease)
	if err != nil || !permit.Allowed() || ctx.Err() != nil {
		return err
	}
	success := result.Status == "succeeded"
	if !success && !eventdeliveries.IsTargetFailure(result) {
		return nil
	}
	// 上报返回异常时可能已在 Redis 生效，保留未确认的探测租约至自然过期。
	if err := e.breaker.Record(ctx, permit, success); err != nil {
		slog.WarnContext(ctx, "熔断统计失败，投递结果已保存", "endpoint_id", endpoint, "delivery_id", lease.Delivery.ID, "generation", lease.Generation)
	}
	permit = circuitbreaker.Permit{}
	return nil
}

// deliver 在并发许可内执行限流、发送和结果事务。work 提前截止，为 ctx 下的回写留出时间。
// 仅将成功提交的外部请求结果交回熔断器，延期和失效租约均返回空结果。
func (e *Executor) deliver(ctx, work context.Context, lease eventdeliveries.Lease) (deliveryattempts.Result, error) {
	slot, err := e.slots.Acquire(work, lease.OrganisationID, lease.Delivery.EndpointID, lease.MaxConcurrency)
	if err != nil {
		if ctx.Err() != nil {
			return deliveryattempts.Result{}, ctx.Err()
		}
		reason := eventdeliveries.ConcurrencyUnavailable
		switch {
		case errors.Is(err, concurrency.ErrOrganisationFull):
			reason = eventdeliveries.OrganisationConcurrency
		case errors.Is(err, concurrency.ErrEndpointFull):
			reason = eventdeliveries.EndpointConcurrency
		}
		return deliveryattempts.Result{}, e.deliveries.DeferDelivery(ctx, lease, 0, reason)
	}
	// 取消或失败也要限时释放两个名额。归还失败由租约兜底，不改变投递结果。
	defer func() {
		if err := slot.Release(context.WithoutCancel(ctx)); err != nil {
			slog.WarnContext(ctx, "归还并发许可失败，等待租约到期", "organisation_id", lease.OrganisationID,
				"endpoint_id", lease.Delivery.EndpointID, "delivery_id", lease.Delivery.ID, "generation", lease.Generation)
		}
	}()
	endpoint := lease.Delivery.EndpointID
	if lease.RateLimit != 0 || lease.RateLimitBurst != 0 {
		allowed, wait, err := e.limiter.Allow(work, endpoint, lease.RateLimit, lease.RateLimitBurst)
		if err != nil {
			return deliveryattempts.Result{}, e.deliveries.DeferDelivery(ctx, lease, 0, eventdeliveries.LimiterUnavailable)
		}
		if !allowed {
			return deliveryattempts.Result{}, e.deliveries.DeferDelivery(ctx, lease, wait, eventdeliveries.RateLimited)
		}
	}
	item, started, err := e.deliveries.StartExecution(work, lease)
	if err != nil || !started {
		return deliveryattempts.Result{}, err
	}
	if err := work.Err(); err != nil {
		return deliveryattempts.Result{}, err
	}
	var secret []byte
	if item.Secret != nil {
		secret, err = e.secrets.Decrypt(item.Secret)
		if err != nil {
			// 绑定的密钥无法认证属于确定性失败，不发送无签名请求，也不交给故障恢复循环。
			_, err = e.deliveries.FinishExecution(ctx, lease, item.AttemptID, deliveryattempts.Result{
				Status: "failed", ErrorMessage: "signing_secret_unavailable",
			})
			return deliveryattempts.Result{}, err
		}
		defer clear(secret)
	}
	response := e.sender.Send(work, dispatcher.Request{
		SigningSecret: secret,
		DeliveryID:    lease.Delivery.ID, TargetURL: item.TargetURL,
		EventID: item.EventID, EventType: item.EventType, CreatedAt: item.CreatedAt, Data: item.Data,
	})
	// 父任务中断交给恢复流程。仅 HTTP 子请求超时仍有预算提交本次确定或未知的结果。
	if err := ctx.Err(); err != nil {
		return deliveryattempts.Result{}, err
	}
	result := outcome(response)
	saved, err := e.deliveries.FinishExecution(ctx, lease, item.AttemptID, result)
	if err != nil || !saved {
		return deliveryattempts.Result{}, err
	}
	return result, nil
}

// outcome 只将确定的 2xx 记为成功，发出请求后丢失响应时不能断言对方未处理。
func outcome(response dispatcher.Result) deliveryattempts.Result {
	result := deliveryattempts.Result{
		Status: "failed", HTTPStatusCode: response.StatusCode,
		Duration: response.Duration, HTTPDuration: response.HTTPDuration,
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
