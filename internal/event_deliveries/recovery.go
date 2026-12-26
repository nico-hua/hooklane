package eventdeliveries

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/delivery_attempts"
	"github.com/nico-hua/hooklane/internal/event_deliveries/repo"
	outboxrepo "github.com/nico-hua/hooklane/internal/outbox/repo"
)

// Rescheduled 记录同一投递的旧任务、新任务和新调度代次，仅在恢复事务提交后返回。
type Rescheduled struct {
	DeliveryID, PreviousOutboxID, OutboxID pgtype.UUID
	Generation                             int32
	TraceParent, TraceState                string
}

// RecoverExpired 在同一短事务内按批次关闭过期调度、回收执行权并生成下一代任务。
func (s *Service) RecoverExpired(ctx context.Context, limit int) ([]Rescheduled, error) {
	var result []Rescheduled
	var interrupted int64
	// 每次写入都要覆盖全部锁定行，防止某条投递失去旧任务却没有获得新任务。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		deliveries := repo.New(tx)
		outboxes := outboxrepo.New(tx)
		rows, err := deliveries.LockExpiredDeliveries(ctx, int32(limit))
		if err != nil || len(rows) == 0 {
			return err
		}

		oldIDs := make([]pgtype.UUID, len(rows))
		previous := make(map[pgtype.UUID]pgtype.UUID, len(rows))
		params := repo.ResetExpiredDeliveriesParams{
			DeliveryIds: make([]pgtype.UUID, len(rows)), Generations: make([]int32, len(rows)),
			LockTokens: make([]pgtype.UUID, len(rows)), Deadlines: make([]pgtype.Timestamptz, len(rows)),
		}
		for i, row := range rows {
			oldIDs[i] = row.OutboxID
			previous[row.DeliveryID] = row.OutboxID
			params.DeliveryIds[i], params.Generations[i] = row.DeliveryID, row.Generation
			params.LockTokens[i], params.Deadlines[i] = row.LockToken, row.LockedUntil
		}

		interrupted, err = deliveryattempts.Interrupt(ctx, tx, params.DeliveryIds)
		if err != nil {
			return err
		}
		n, err := outboxes.CloseOutboxes(ctx, oldIDs)
		if err != nil {
			return err
		}
		if n != int64(len(rows)) {
			return fmt.Errorf("期望关闭 %d 条旧调度，实际关闭 %d 条", len(rows), n)
		}
		n, err = deliveries.ResetExpiredDeliveries(ctx, params)
		if err != nil {
			return err
		}
		if n != int64(len(rows)) {
			return fmt.Errorf("期望回收 %d 条执行租约，实际回收 %d 条", len(rows), n)
		}
		created, err := outboxes.CreateNextOutboxes(ctx, params.DeliveryIds)
		if err != nil {
			return err
		}
		if len(created) != len(rows) {
			return fmt.Errorf("期望创建 %d 条新调度，实际创建 %d 条", len(rows), len(created))
		}
		result = make([]Rescheduled, len(created))
		for i, row := range created {
			result[i] = Rescheduled{
				DeliveryID: row.DeliveryID, PreviousOutboxID: previous[row.DeliveryID],
				OutboxID: row.ID, Generation: row.Generation,
				TraceParent: row.TraceParent, TraceState: row.TraceState,
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("回收过期执行租约: %w", err)
	}
	// 已领取但尚未开始尝试的投递只计恢复，不增加未知尝试数。
	for range interrupted {
		s.metrics.FinishAttempt("unknown")
	}
	for range result {
		s.metrics.Recover("processing")
	}
	return result, nil
}
