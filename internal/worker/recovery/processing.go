package recovery

import (
	"context"
	"time"

	"github.com/nico-hua/hooklane/internal/tracing"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// RecoverProcessing 回收一批过期执行租约，只有在整个事务提交成功后才记录换代结果。
func (r *Recovery) RecoverProcessing(ctx context.Context) (int, error) {
	dbCtx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	started := time.Now()
	rows, err := r.deliveries.RecoverExpired(dbCtx, r.cfg.BatchSize)
	if err != nil {
		return 0, err
	}
	// 只追踪实际换代的记录。每行继承各自原始事件的上下文，避免同批恢复的投递串联。
	committed := time.Now()
	for _, row := range rows {
		parent := tracing.Restore(ctx, row.TraceParent, row.TraceState)
		recoveryCtx, span := tracing.Start(parent, "delivery.recover", trace.WithTimestamp(started))
		span.SetAttributes(attribute.String("recovery", "processing"), attribute.String("delivery_id", row.DeliveryID.String()),
			attribute.Int("generation", int(row.Generation)))
		r.logger.InfoContext(recoveryCtx, "过期投递已生成新调度", "recovery", "processing", "result", "ready",
			"delivery_id", row.DeliveryID.String(), "previous_outbox_id", row.PreviousOutboxID.String(),
			"outbox_id", row.OutboxID.String(), "generation", row.Generation)
		span.End(trace.WithTimestamp(committed))
	}
	return len(rows), nil
}
