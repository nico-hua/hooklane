package eventdeliveries

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/event_deliveries/repo"
	outboxrepo "github.com/nico-hua/hooklane/internal/outbox/repo"
	"github.com/nico-hua/hooklane/internal/tracing"
	"go.opentelemetry.io/otel/attribute"
)

// DeferReason 区分端点策略拒绝与无法确认是否应当放行的基础设施异常。
type DeferReason string

const (
	// OrganisationConcurrency 表示组织内所有项目共用的并发额度耗尽。
	OrganisationConcurrency DeferReason = "organisation_concurrency"
	// EndpointConcurrency 表示端点的并发额度耗尽。
	EndpointConcurrency DeferReason = "endpoint_concurrency"
	// ConcurrencyUnavailable 表示未能确认是否获得并发许可。
	ConcurrencyUnavailable DeferReason = "concurrency_unavailable"
	// RateLimited 表示端点令牌不足。
	RateLimited DeferReason = "rate_limited"
	// LimiterUnavailable 表示暂时无法取得限流结果。
	LimiterUnavailable DeferReason = "limiter_unavailable"
	// CircuitOpen 表示冷却尚未结束。
	CircuitOpen DeferReason = "circuit_open"
	// ProbeBusy 表示已有消费者在探测同一端点。
	ProbeBusy DeferReason = "probe_busy"
	// BreakerUnavailable 表示暂时无法确认熔断状态。
	BreakerUnavailable DeferReason = "breaker_unavailable"
)

// DeferDelivery 只推进调度代次，保留业务重试预算。失效租约幂等结束，其他写入错误留给故障恢复处理。
func (s *Service) DeferDelivery(ctx context.Context, lease Lease, wait time.Duration, reason DeferReason) error {
	// 至少延迟 100 毫秒并错开同时到期的任务，Redis 故障时降低反复换代的频率。
	jitter := 50 * time.Millisecond
	switch reason {
	case LimiterUnavailable, BreakerUnavailable, ConcurrencyUnavailable:
		wait = 5 * time.Second
	case OrganisationConcurrency, EndpointConcurrency:
		// 许可通常早于租约到期主动归还。错峰复查，避免短请求等满租期或忙时频繁换代。
		wait, jitter = time.Second, time.Second
	case CircuitOpen:
		jitter = time.Second
	case ProbeBusy:
		// 探测可能提前完成，不必等满整个租期，也避免每百毫秒就创建一代。
		wait = min(max(wait, time.Second), 3*time.Second)
		jitter = 500 * time.Millisecond
	case RateLimited:
		// 令牌桶已给出补足单枚令牌所需时间。
	default:
		return errors.New("未知的延期原因")
	}
	delay := max(wait, 100*time.Millisecond) + rand.N(jitter)
	ctx, span := tracing.Start(ctx, "delivery.defer")
	defer span.End()
	span.SetAttributes(attribute.String("delivery_id", lease.Delivery.ID), attribute.String("reason", string(reason)),
		attribute.Int("generation", int(lease.Generation)))
	// 先锁投递再锁同代 Outbox。整个事务内不访问 Redis，也不创建尝试记录。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		locked, err := lockExecution(ctx, tx, lease)
		if err != nil {
			return err
		}
		out := outboxrepo.New(tx)
		n, err := out.CloseOutboxes(ctx, []pgtype.UUID{locked.outboxID})
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("未关闭延期前的调度")
		}
		generation, err := repo.New(tx).DeferDelivery(ctx, repo.DeferDeliveryParams{
			DeliveryID: locked.deliveryID, Generation: lease.Generation, LockToken: lease.LockToken,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			// 等待 Outbox 行锁后租约可能已过期，必须连同旧调度的关闭一起回滚。
			if _, err := checkLease(ctx, tx, locked.deliveryID, lease); err != nil {
				return err
			}
			return errors.New("未能推迟当前投递")
		}
		if err != nil {
			return err
		}
		n, err = out.CreateDeferredOutbox(ctx, outboxrepo.CreateDeferredOutboxParams{
			DeliveryID: locked.deliveryID, Generation: generation,
			Delay: pgtype.Interval{Microseconds: delay.Microseconds(), Valid: true},
		})
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("未能创建延期后的调度")
		}
		return nil
	})
	if errors.Is(err, errLeaseLost) {
		span.SetAttributes(attribute.Bool("lease_lost", true))
		return nil
	}
	if err != nil {
		tracing.Fail(span, "defer_failed")
		return fmt.Errorf("推迟端点投递: %w", err)
	}
	span.SetAttributes(attribute.Int("next_generation", int(lease.Generation+1)))
	s.metrics.DeferDelivery(string(reason))
	s.logger.InfoContext(ctx, "端点投递已推迟", "reason", reason, "organisation_id", lease.OrganisationID, "endpoint_id", lease.Delivery.EndpointID,
		"delivery_id", lease.Delivery.ID, "generation", lease.Generation, "next_generation", lease.Generation+1, "delay", delay)
	return nil
}
