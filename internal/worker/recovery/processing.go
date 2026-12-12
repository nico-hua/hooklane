package recovery

import "context"

// RecoverProcessing 回收一批过期执行租约，只有在整个事务提交成功后才记录换代结果。
func (r *Recovery) RecoverProcessing(ctx context.Context) (int, error) {
	dbCtx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	rows, err := r.deliveries.RecoverExpired(dbCtx, r.cfg.BatchSize)
	if err != nil {
		return 0, err
	}
	for _, row := range rows {
		r.logger.Info("过期投递已生成新调度", "recovery", "processing", "result", "ready",
			"delivery_id", row.DeliveryID.String(), "previous_outbox_id", row.PreviousOutboxID.String(),
			"outbox_id", row.OutboxID.String(), "generation", row.Generation)
	}
	return len(rows), nil
}
