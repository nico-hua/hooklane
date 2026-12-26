// Package consumer 负责 Asynq 消费、投递任务校验、执行权领取和执行器交接。
package consumer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/tracing"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Executor 接收已提交的执行租约，须响应上下文取消，并在后续回写时校验代次和令牌。
type Executor interface {
	Execute(ctx context.Context, lease eventdeliveries.Lease) error
}

// Handler 对单次领取和执行共用一个超时预算，不持有数据库事务调用执行器。
type Handler struct {
	deliveries     *eventdeliveries.Service
	executor       Executor
	lease, timeout time.Duration
	logger         *slog.Logger
	metrics        *metrics.Worker
}

// WithMetrics 返回绑定本进程活跃任务计数器的处理器副本。
func (h Handler) WithMetrics(m *metrics.Worker) *Handler {
	h.metrics = m
	return &h
}

// ValidateConfig 检查单个 Worker 的消费并发与任务期限。
func ValidateConfig(concurrency int, lease, timeout time.Duration) error {
	if concurrency < 1 || concurrency > 128 {
		return errors.New("WORKER_CONCURRENCY 必须在 1 到 128 之间")
	}
	return validateTiming(lease, timeout)
}

// validateTiming 为领取后的数据库回写至少保留五秒，限制单次任务和停机排空时间。
func validateTiming(lease, timeout time.Duration) error {
	switch {
	case timeout < time.Millisecond || timeout > 30*time.Second:
		return errors.New("DELIVERY_TASK_TIMEOUT 必须在 1ms 到 30s 之间")
	case lease < timeout+5*time.Second || lease > 24*time.Hour:
		return errors.New("DELIVERY_LEASE_DURATION 必须比任务超时至少长 5s，且不超过 24h")
	}
	return nil
}

// NewHandler 仅在投递服务和执行器都已装配时允许创建消费者。
func NewHandler(service *eventdeliveries.Service, executor Executor, lease, timeout time.Duration, logger *slog.Logger) (*Handler, error) {
	if service == nil || executor == nil || logger == nil {
		return nil, errors.New("缺少投递服务、执行器或日志记录器")
	}
	if err := validateTiming(lease, timeout); err != nil {
		return nil, err
	}
	return &Handler{deliveries: service, executor: executor, lease: lease, timeout: timeout, logger: logger}, nil
}

// parseID 只接收带标准连字符的非零 UUID，防止宽松的数据库解码器忽略分隔符错误。
func parseID(raw string) (pgtype.UUID, bool) {
	var id pgtype.UUID
	if len(raw) != 36 || id.Scan(raw) != nil || id.Bytes == [16]byte{} || !strings.EqualFold(id.String(), raw) {
		return pgtype.UUID{}, false
	}
	return id, true
}

// parseTask 在访问数据库前检查消息与 Asynq 任务标识，不将不可信载荷写入日志或重试错误。
func parseTask(task *asynq.Task, taskID string) (pgtype.UUID, pgtype.UUID, int32, error) {
	invalid := fmt.Errorf("投递消息无效: %w", asynq.SkipRetry)
	if task == nil || task.Type() != queue.TaskType {
		return pgtype.UUID{}, pgtype.UUID{}, 0, invalid
	}
	message, err := queue.DecodeTask(task.Payload())
	if err != nil || message.Generation < 1 || taskID != message.OutboxID {
		return pgtype.UUID{}, pgtype.UUID{}, 0, invalid
	}
	outboxID, ok := parseID(message.OutboxID)
	deliveryID, valid := parseID(message.DeliveryID)
	if !ok || !valid {
		return pgtype.UUID{}, pgtype.UUID{}, 0, invalid
	}
	return outboxID, deliveryID, message.Generation, nil
}

// ProcessTask 先核实 PostgreSQL 中的执行权，再将已提交的租约交给执行器。领取后的失败不能直接重做投递。
func (h *Handler) ProcessTask(ctx context.Context, task *asynq.Task) error {
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	id, _ := asynq.GetTaskID(ctx)
	outboxID, deliveryID, generation, err := parseTask(task, id)
	if err != nil {
		h.logger.WarnContext(ctx, "拒绝非法投递消息")
		return err
	}
	log := h.logger.With("outbox_id", id, "delivery_id", deliveryID.String(), "generation", generation)
	claimStart := time.Now()
	lease, result, err := h.deliveries.Claim(ctx, outboxID, deliveryID, generation, h.lease)
	claimEnd := time.Now()
	// 领取提交后才拿到可信的父上下文。按实测时间补记领取区间，避免追踪引入额外的数据库查询。
	ctx = tracing.Restore(ctx, lease.TraceParent, lease.TraceState)
	ctx, process := tracing.Start(ctx, "delivery.process", trace.WithTimestamp(started), trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(attribute.String("outbox_id", id), attribute.String("delivery_id", deliveryID.String()), attribute.Int("generation", int(generation))))
	defer process.End()
	_, claim := tracing.Start(ctx, "delivery.claim", trace.WithTimestamp(claimStart))
	if err != nil {
		tracing.Fail(claim, "claim_failed")
	} else {
		claim.SetAttributes(attribute.String("result", string(result)))
	}
	claim.End(trace.WithTimestamp(claimEnd))
	if err != nil {
		tracing.Fail(process, "claim_failed")
		log.WarnContext(ctx, "投递领取事务失败")
		return errors.New("投递领取事务失败")
	}
	switch result {
	case eventdeliveries.Claimed:
		process.SetAttributes(attribute.String("event_id", lease.Delivery.EventID), attribute.String("endpoint_id", lease.Delivery.EndpointID))
		// 只有取得有效租约才占用执行计数，提前退出或异常也要归还。
		h.metrics.StartTask()
		defer h.metrics.EndTask()
		if ctx.Err() != nil || h.executor.Execute(ctx, lease) != nil {
			tracing.Fail(process, "execution_interrupted")
			log.ErrorContext(ctx, "投递执行未完成，保留租约等待恢复")
			return fmt.Errorf("执行中断，等待恢复: %w", asynq.SkipRetry)
		}
		return nil
	case eventdeliveries.Duplicate, eventdeliveries.Stale, eventdeliveries.Closed:
		log.InfoContext(ctx, "忽略重复或已失效的投递任务", "result", result)
		return nil
	case eventdeliveries.NotReady:
		log.InfoContext(ctx, "投递暂时不可领取，等待队列重试")
		return errors.New("投递暂时不可领取")
	case eventdeliveries.RecoveryRequired:
		tracing.Fail(process, "lease_expired")
		log.WarnContext(ctx, "执行租约已过期，等待恢复")
		return fmt.Errorf("投递等待恢复: %w", asynq.SkipRetry)
	default:
		tracing.Fail(process, "invalid_task")
		log.WarnContext(ctx, "拒绝与数据库不符的投递任务", "result", result)
		return fmt.Errorf("投递关联或代次无效: %w", asynq.SkipRetry)
	}
}
