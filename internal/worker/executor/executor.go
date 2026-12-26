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
	"github.com/nico-hua/hooklane/internal/tracing"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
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
		checkCtx, check := tracing.Start(work, "circuitbreaker.check")
		permit, err = e.breaker.Allow(checkCtx, endpoint)
		check.SetAttributes(attribute.Bool("probe", permit.Probe()))
		endCheck(check, permit.Allowed(), err)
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

// endCheck 区分正常的保护策略拒绝和无法取得检查结果的基础设施故障。
func endCheck(span trace.Span, allowed bool, err error) {
	span.SetAttributes(attribute.Bool("allowed", allowed))
	if err != nil && !errors.Is(err, concurrency.ErrOrganisationFull) && !errors.Is(err, concurrency.ErrEndpointFull) {
		tracing.Fail(span, "check_unavailable")
	}
	span.End()
}

// deliver 在并发许可内执行限流、发送和结果事务。work 提前截止，为 ctx 下的回写留出时间。
// 仅将成功提交的外部请求结果交回熔断器，延期和失效租约均返回空结果。
func (e *Executor) deliver(ctx, work context.Context, lease eventdeliveries.Lease) (deliveryattempts.Result, error) {
	acquireCtx, acquire := tracing.Start(work, "concurrency.acquire")
	slot, err := e.slots.Acquire(acquireCtx, lease.OrganisationID, lease.Delivery.EndpointID, lease.MaxConcurrency)
	endCheck(acquire, err == nil, err)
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
		checkCtx, check := tracing.Start(work, "ratelimit.check")
		allowed, wait, err := e.limiter.Allow(checkCtx, endpoint, lease.RateLimit, lease.RateLimitBurst)
		endCheck(check, allowed, err)
		if err != nil {
			return deliveryattempts.Result{}, e.deliveries.DeferDelivery(ctx, lease, 0, eventdeliveries.LimiterUnavailable)
		}
		if !allowed {
			return deliveryattempts.Result{}, e.deliveries.DeferDelivery(ctx, lease, wait, eventdeliveries.RateLimited)
		}
	}
	startCtx, start := tracing.Start(work, "delivery.start")
	item, started, err := e.deliveries.StartExecution(startCtx, lease)
	if err != nil {
		tracing.Fail(start, "start_failed")
	} else if started {
		start.SetAttributes(attribute.Int("attempt_number", int(item.AttemptNumber)))
	}
	start.End()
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
			tracing.Fail(trace.SpanFromContext(ctx), "signing_secret_unavailable")
			_, err = e.finish(ctx, lease, item, deliveryattempts.Result{
				Status: "failed", ErrorMessage: "signing_secret_unavailable",
			})
			return deliveryattempts.Result{}, err
		}
		defer clear(secret)
	}
	result := e.dispatch(work, dispatcher.Request{
		SigningSecret: secret,
		DeliveryID:    lease.Delivery.ID, TargetURL: item.TargetURL,
		EventID: item.EventID, EventType: item.EventType, CreatedAt: item.CreatedAt, Data: item.Data,
	})
	// 父任务中断交给恢复流程。仅 HTTP 子请求超时仍有预算提交本次确定或未知的结果。
	if err := ctx.Err(); err != nil {
		return deliveryattempts.Result{}, err
	}
	saved, err := e.finish(ctx, lease, item, result)
	if err != nil || !saved {
		return deliveryattempts.Result{}, err
	}
	return result, nil
}

// dispatch 追踪一次 HTTP 投递，仅记录数值状态码和已知错误类别，不把内部追踪头传给外部端点。
func (e *Executor) dispatch(ctx context.Context, request dispatcher.Request) deliveryattempts.Result {
	ctx, span := tracing.Start(ctx, "http.dispatch", trace.WithSpanKind(trace.SpanKindClient))
	defer span.End()
	result := outcome(e.sender.Send(ctx, request))
	if result.HTTPStatusCode != 0 {
		span.SetAttributes(attribute.Int("http.response.status_code", result.HTTPStatusCode))
	}
	if result.Status != "succeeded" {
		switch result.ErrorMessage {
		case "http_status", "invalid_response", "invalid_event", "blocked_target", "signing_secret_unavailable",
			"timeout", "connection_failed", "connection_lost", "canceled":
			tracing.Fail(span, result.ErrorMessage)
		default:
			tracing.Fail(span, "dispatch_failed")
		}
	}
	return result
}

// finish 分开记录尝试结果与回写是否成功，HTTP 失败本身不会让已经提交的事务报错。
func (e *Executor) finish(ctx context.Context, lease eventdeliveries.Lease, item eventdeliveries.Execution, result deliveryattempts.Result) (bool, error) {
	ctx, span := tracing.Start(ctx, "delivery.finish", trace.WithAttributes(
		attribute.String("result", result.Status), attribute.Int("attempt_number", int(item.AttemptNumber))))
	defer span.End()
	saved, err := e.deliveries.FinishExecution(ctx, lease, item.AttemptID, result)
	span.SetAttributes(attribute.Bool("saved", saved))
	if err != nil {
		tracing.Fail(span, "finish_failed")
	}
	return saved, err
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
