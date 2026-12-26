package eventdeliveries

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/delivery_attempts"
	attemptrepo "github.com/nico-hua/hooklane/internal/delivery_attempts/repo"
	"github.com/nico-hua/hooklane/internal/endpoint_secrets"
	"github.com/nico-hua/hooklane/internal/event_deliveries/repo"
	outboxrepo "github.com/nico-hua/hooklane/internal/outbox/repo"
)

// Execution 是尝试提交后交给执行器的不可变投递快照。
type Execution struct {
	Secret                        *endpointsecrets.Snapshot `json:"-"`
	AttemptID                     pgtype.UUID
	AttemptNumber                 int32
	EventID, EventType, TargetURL string
	Data                          []byte
	CreatedAt                     time.Time
}

var errLeaseLost = errors.New("投递执行权已失效")

// checkLease 锁定投递并读取已安排的业务重试次数，以数据库实时时钟识别过期的执行权。
func checkLease(ctx context.Context, tx pgx.Tx, id pgtype.UUID, lease Lease) (int32, error) {
	count, err := repo.New(tx).LockExecution(ctx, repo.LockExecutionParams{
		DeliveryID: id, Generation: lease.Generation, LockToken: lease.LockToken,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errLeaseLost
	}
	return count, err
}

type executionLock struct {
	deliveryID, outboxID pgtype.UUID
	retryCount           int32
}

// lockExecution 开始、结束和保护性延期均先锁投递并核验实时租约，再锁同代调度。
func lockExecution(ctx context.Context, tx pgx.Tx, lease Lease) (executionLock, error) {
	var locked executionLock
	if err := locked.deliveryID.Scan(lease.Delivery.ID); err != nil {
		return locked, err
	}
	var err error
	locked.retryCount, err = checkLease(ctx, tx, locked.deliveryID, lease)
	if err != nil {
		return locked, err
	}
	locked.outboxID, err = outboxrepo.New(tx).LockExecutionOutbox(ctx, outboxrepo.LockExecutionOutboxParams{
		DeliveryID: locked.deliveryID, Generation: lease.Generation,
	})
	return locked, err
}

// StartExecution 在投递行锁内分配尝试序号。重复或失去执行权时返回 false，只有提交成功才允许发送。
func (s *Service) StartExecution(ctx context.Context, lease Lease) (Execution, bool, error) {
	var item Execution
	var attempt attemptrepo.StartAttemptRow
	// 使用数据库当前关联关系和历史地址，忽略调用方传入的业务字段。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		locked, err := lockExecution(ctx, tx, lease)
		if err != nil {
			return err
		}
		id := locked.deliveryID
		event, err := repo.New(tx).GetExecutionEvent(ctx, id)
		if err != nil {
			return err
		}
		snapshot, err := endpointsecrets.LoadSnapshot(ctx, tx, event.EndpointID, event.SigningSecretID)
		if err != nil {
			return err
		}
		attempts := attemptrepo.New(tx)
		attempt, err = attempts.StartAttempt(ctx, attemptrepo.StartAttemptParams{
			DeliveryID: id, Generation: lease.Generation, LockToken: lease.LockToken,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			exists, err := attempts.HasAttempt(ctx, attemptrepo.HasAttemptParams{DeliveryID: id, Generation: lease.Generation})
			if err != nil || exists {
				return err
			}
			if _, err := checkLease(ctx, tx, id, lease); err != nil {
				return err
			}
			return errors.New("未创建投递尝试")
		}
		if err != nil {
			return err
		}
		item = Execution{
			Secret: snapshot, AttemptNumber: attempt.AttemptNumber,
			AttemptID: attempt.ID, EventID: event.EventID.String(), EventType: event.EventType,
			TargetURL: event.TargetUrl, Data: event.Data, CreatedAt: event.CreatedAt.Time,
		}
		return nil
	})
	if errors.Is(err, errLeaseLost) {
		return Execution{}, false, nil
	}
	if err != nil {
		return Execution{}, false, fmt.Errorf("准备投递尝试: %w", err)
	}
	// 延期与故障恢复可在首次尝试前推进代次。两个时间点都取数据库实际保存的值。
	if attempt.AttemptNumber == 1 {
		s.metrics.ObserveFirstAttempt(attempt.StartedAt.Time.Sub(item.CreatedAt))
	}
	return item, item.AttemptID.Valid, nil
}

// FinishExecution 把尝试、投递和调度一起提交。仅返回 true 时才允许上报熔断样本，过期执行者返回 false。
func (s *Service) FinishExecution(ctx context.Context, lease Lease, attemptID pgtype.UUID, result deliveryattempts.Result) (bool, error) {
	var saved repo.FinishDeliveryRow
	// 若更新尝试期间租约过期，必须先回滚本事务，再向消费者报告幂等结束。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		locked, err := lockExecution(ctx, tx, lease)
		if err != nil {
			return err
		}
		id := locked.deliveryID
		if err := deliveryattempts.Finish(ctx, tx, attemptID, id, lease.Generation, result); err != nil {
			return err
		}
		status, delay := s.retry.next(result, locked.retryCount)
		saved, err = repo.New(tx).FinishDelivery(ctx, repo.FinishDeliveryParams{
			DeliveryID: id, Generation: lease.Generation, LockToken: lease.LockToken, FinalStatus: status,
			RetryDelay: pgtype.Interval{Microseconds: delay.Microseconds(), Valid: delay > 0},
		})
		if errors.Is(err, pgx.ErrNoRows) {
			// 有效租约下零行更新属于写入故障，不能与正常的租约到期混淆。
			if _, err := checkLease(ctx, tx, id, lease); err != nil {
				return err
			}
			return errors.New("未更新当前投递状态")
		}
		if err != nil {
			return err
		}
		n, err := outboxrepo.New(tx).CloseOutboxes(ctx, []pgtype.UUID{locked.outboxID})
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("未关闭当前投递调度")
		}
		return nil
	})
	if errors.Is(err, errLeaseLost) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("提交投递结果: %w", err)
	}
	// 只统计已提交的结果。本地拦截和密钥错误会结束尝试，但未进入 HTTP 客户端。
	s.metrics.FinishAttempt(result.Status)
	if result.HTTPDuration > 0 {
		s.metrics.ObserveDeliveryHTTP(result.HTTPDuration)
	}
	if saved.NextRetryAt.Valid {
		s.metrics.ScheduleRetry()
		s.logger.InfoContext(ctx, "已安排投递重试", "delivery_id", lease.Delivery.ID,
			"generation", lease.Generation, "retry_count", saved.RetryCount, "next_retry_at", saved.NextRetryAt.Time,
			"reason", result.ErrorMessage, "http_status", result.HTTPStatusCode)
	} else {
		s.metrics.FinishDelivery(saved.Status)
	}
	return true, nil
}
