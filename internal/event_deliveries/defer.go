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
)

// DeferDelivery 只推进调度代次，保留业务重试预算。失效租约幂等结束，其他写入错误留给故障恢复处理。
func (s *Service) DeferDelivery(ctx context.Context, lease Lease, wait time.Duration, unavailable bool) error {
	// 至少延迟 100 毫秒并错开同时到期的任务，Redis 故障时降低反复换代的频率。
	reason := "rate_limited"
	if unavailable {
		reason = "limiter_unavailable"
		wait = 5 * time.Second
	}
	delay := max(wait, 100*time.Millisecond) + rand.N(50*time.Millisecond)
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
			return errors.New("未关闭限流前的调度")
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
			return errors.New("未能创建限流后的调度")
		}
		return nil
	})
	if errors.Is(err, errLeaseLost) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("推迟端点投递: %w", err)
	}
	s.logger.InfoContext(ctx, "端点投递已推迟", "reason", reason, "endpoint_id", lease.Delivery.EndpointID,
		"delivery_id", lease.Delivery.ID, "generation", lease.Generation, "next_generation", lease.Generation+1, "delay", delay)
	return nil
}
