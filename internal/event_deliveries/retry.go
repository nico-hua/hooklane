package eventdeliveries

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/delivery_attempts"
	"github.com/nico-hua/hooklane/internal/event_deliveries/repo"
	outboxrepo "github.com/nico-hua/hooklane/internal/outbox/repo"
	"github.com/nico-hua/hooklane/internal/tracing"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// RetryPolicy 只控制已完成的业务尝试是否再次排期，不改变队列重试和租约恢复。
type RetryPolicy struct {
	Enabled    bool
	MaxRetries int
	BaseDelay  time.Duration
	MaxDelay   time.Duration
}

// DefaultRetryPolicy 返回首次投递之外最多再试五次的默认策略。
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{Enabled: true, MaxRetries: 5, BaseDelay: 10 * time.Second, MaxDelay: 30 * time.Minute}
}

// Validate 保证计数适合数据库整数且抖动后的延迟能用数据库微秒精度表示。
func (p RetryPolicy) Validate() error {
	switch {
	case p.MaxRetries < 0 || p.MaxRetries >= math.MaxInt32:
		return errors.New("DELIVERY_MAX_RETRIES 必须为非负整数且小于 2147483647")
	case p.BaseDelay < time.Millisecond:
		return errors.New("DELIVERY_RETRY_BASE_DELAY 至少为 1ms")
	case p.MaxDelay < p.BaseDelay:
		return errors.New("DELIVERY_RETRY_MAX_DELAY 不能小于初始延迟")
	}
	return nil
}

// IsTargetFailure 识别参与重试与熔断的目标故障，不受剩余重试次数和重试开关影响。
func IsTargetFailure(result deliveryattempts.Result) bool {
	if code := result.HTTPStatusCode; code != 0 {
		return code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || (code >= 500 && code <= 599)
	}
	switch result.ErrorMessage {
	case "timeout", "connection_failed", "connection_lost":
		return true
	}
	return false
}

// delay 按从一开始的重试次数计算 Equal Jitter，翻倍前先限制增量，避免大次数和长时长溢出。
func (p RetryPolicy) delay(number int32, random func(int64) int64) time.Duration {
	bound := p.BaseDelay
	for n := int32(1); n < number && bound < p.MaxDelay; n++ {
		bound += min(bound, p.MaxDelay-bound)
	}
	// 在 PostgreSQL 可表示的微秒区间内均匀取值，包含上下界。
	low := (bound-1).Microseconds()/2 + 1
	return time.Duration(low+random(bound.Microseconds()-low+1)) * time.Microsecond
}

// next 根据行锁内读取的已安排次数决定结果，零延迟表示本次处理结束。
func (p RetryPolicy) next(result deliveryattempts.Result, count int32) (string, time.Duration) {
	if result.Status == "succeeded" {
		return "succeeded", 0
	}
	if !p.Enabled || int(count) >= p.MaxRetries || !IsTargetFailure(result) {
		return "dead_letter", 0
	}
	return "retry_scheduled", p.delay(count+1, rand.Int64N)
}

// ScheduleRetries 在一个短事务中锁定到期投递、推进代次并写入对应的 Outbox。只在提交后报告成功数量。
func (s *Service) ScheduleRetries(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > 500 {
		return 0, errors.New("重试调度批量必须在 1 到 500 之间")
	}
	started := time.Now()
	var due []repo.LockDueRetriesRow
	var created []outboxrepo.CreateNextOutboxesRow
	// 多个实例跳过彼此持有的锁，任何一条投递未完成换代时回滚整个批次。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := repo.New(tx)
		var err error
		due, err = q.LockDueRetries(ctx, int32(limit))
		if err != nil || len(due) == 0 {
			return err
		}
		params := repo.AdvanceDueRetriesParams{
			DeliveryIds: make([]pgtype.UUID, len(due)), Generations: make([]int32, len(due)),
		}
		for i, row := range due {
			params.DeliveryIds[i], params.Generations[i] = row.ID, row.Generation
		}
		n, err := q.AdvanceDueRetries(ctx, params)
		if err != nil {
			return err
		}
		if n != int64(len(due)) {
			return fmt.Errorf("期望推进 %d 条重试投递，实际推进 %d 条", len(due), n)
		}
		created, err = outboxrepo.New(tx).CreateNextOutboxes(ctx, params.DeliveryIds)
		if err != nil {
			return err
		}
		if len(created) != len(due) {
			return fmt.Errorf("期望创建 %d 条重试调度，实际创建 %d 条", len(due), len(created))
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("调度到期投递: %w", err)
	}
	// 同一批可能包含不同事件。RETURNING 不保证顺序，按投递 ID 配对，所有 Span 共用事务耗时。
	committed := time.Now()
	retries := make(map[pgtype.UUID]int32, len(due))
	for _, row := range due {
		retries[row.ID] = row.RetryCount
	}
	for _, row := range created {
		parent := tracing.Restore(ctx, row.TraceParent, row.TraceState)
		retryCtx, span := tracing.Start(parent, "delivery.retry", trace.WithTimestamp(started))
		span.SetAttributes(attribute.String("delivery_id", row.DeliveryID.String()), attribute.Int("generation", int(row.Generation)),
			attribute.Int("retry_count", int(retries[row.DeliveryID])))
		s.logger.InfoContext(retryCtx, "投递重试已生成新调度", "delivery_id", row.DeliveryID.String(),
			"generation", row.Generation, "retry_count", retries[row.DeliveryID])
		span.End(trace.WithTimestamp(committed))
	}
	return len(due), nil
}
