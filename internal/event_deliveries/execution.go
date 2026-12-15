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
	EventID, EventType, TargetURL string
	Data                          []byte
	CreatedAt                     time.Time
}

var errLeaseLost = errors.New("投递执行权已失效")

// checkLease 锁定投递，以数据库时钟识别旧执行权。写入被跳过时亦可用于区分过期和异常。
func checkLease(ctx context.Context, tx pgx.Tx, id pgtype.UUID, lease Lease) error {
	_, err := repo.New(tx).LockExecution(ctx, repo.LockExecutionParams{
		DeliveryID: id, Generation: lease.Generation, LockToken: lease.LockToken,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return errLeaseLost
	}
	return err
}

// lockExecution 两个短事务均先锁投递并核验实时租约，再锁同代调度，最后才允许写入尝试。
func lockExecution(ctx context.Context, tx pgx.Tx, lease Lease) (pgtype.UUID, pgtype.UUID, error) {
	var id pgtype.UUID
	if err := id.Scan(lease.Delivery.ID); err != nil {
		return id, pgtype.UUID{}, err
	}
	if err := checkLease(ctx, tx, id, lease); err != nil {
		return id, pgtype.UUID{}, err
	}
	outboxID, err := outboxrepo.New(tx).LockExecutionOutbox(ctx, outboxrepo.LockExecutionOutboxParams{
		DeliveryID: id, Generation: lease.Generation,
	})
	return id, outboxID, err
}

// StartExecution 在投递行锁内分配尝试序号。重复或失去执行权时返回 false，只有提交成功才允许发送。
func (s *Service) StartExecution(ctx context.Context, lease Lease) (Execution, bool, error) {
	var item Execution
	// 使用数据库当前关联关系和历史地址，忽略调用方传入的业务字段。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		id, _, err := lockExecution(ctx, tx, lease)
		if err != nil {
			return err
		}
		event, err := repo.New(tx).GetExecutionEvent(ctx, id)
		if err != nil {
			return err
		}
		snapshot, err := endpointsecrets.LoadSnapshot(ctx, tx, event.EndpointID, event.SigningSecretID)
		if err != nil {
			return err
		}
		attempts := attemptrepo.New(tx)
		attemptID, err := attempts.StartAttempt(ctx, attemptrepo.StartAttemptParams{
			DeliveryID: id, Generation: lease.Generation, LockToken: lease.LockToken,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			exists, err := attempts.HasAttempt(ctx, attemptrepo.HasAttemptParams{DeliveryID: id, Generation: lease.Generation})
			if err != nil || exists {
				return err
			}
			if err := checkLease(ctx, tx, id, lease); err != nil {
				return err
			}
			return errors.New("未创建投递尝试")
		}
		if err != nil {
			return err
		}
		item = Execution{
			Secret:    snapshot,
			AttemptID: attemptID, EventID: event.EventID.String(), EventType: event.EventType,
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
	return item, item.AttemptID.Valid, nil
}

// FinishExecution 把尝试、投递和调度一起提交。旧执行者即使收到成功响应也不能覆盖新代次。
func (s *Service) FinishExecution(ctx context.Context, lease Lease, attemptID pgtype.UUID, result deliveryattempts.Result) error {
	// 若更新尝试期间租约过期，必须先回滚本事务，再向消费者报告幂等结束。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		id, outboxID, err := lockExecution(ctx, tx, lease)
		if err != nil {
			return err
		}
		if err := deliveryattempts.Finish(ctx, tx, attemptID, id, lease.Generation, result); err != nil {
			return err
		}
		status := "dead_letter"
		if result.Status == "succeeded" {
			status = "succeeded"
		}
		n, err := repo.New(tx).FinishDelivery(ctx, repo.FinishDeliveryParams{
			DeliveryID: id, Generation: lease.Generation, LockToken: lease.LockToken, FinalStatus: status,
		})
		if err != nil {
			return err
		}
		if n != 1 {
			// 有效租约下零行更新属于写入故障，不能与正常的租约到期混淆。
			if err := checkLease(ctx, tx, id, lease); err != nil {
				return err
			}
			return errors.New("未更新当前投递状态")
		}
		n, err = outboxrepo.New(tx).CloseOutboxes(ctx, []pgtype.UUID{outboxID})
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("未关闭当前投递调度")
		}
		return nil
	})
	if errors.Is(err, errLeaseLost) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("提交投递结果: %w", err)
	}
	return nil
}
