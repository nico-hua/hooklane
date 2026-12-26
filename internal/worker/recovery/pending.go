package recovery

import (
	"context"
	"errors"

	"github.com/hibiken/asynq"
	"github.com/nico-hua/hooklane/internal/outbox"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/queue/inspection"
)

// RecoverPending 核查一页已发布的待投递任务。正常排队和查询异常的记录也推进游标，下一轮再检查。
func (r *Recovery) RecoverPending(ctx context.Context) (int, error) {
	if !r.pendingMu.TryLock() {
		return 0, nil
	}
	defer r.pendingMu.Unlock()

	readCtx, cancel := context.WithTimeout(ctx, dbTimeout)
	items, err := outbox.ListPendingPublications(readCtx, r.pool, r.after, r.cfg.PendingTimeout, r.cfg.BatchSize)
	cancel()
	if err != nil {
		return 0, err
	}

	count := 0
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		r.after = item
		if r.checkPublication(ctx, item) {
			count++
		}
	}
	if len(items) < r.cfg.BatchSize {
		r.after = outbox.Publication{}
	}
	return count, ctx.Err()
}

// checkPublication 先在数据库事务外核实队列，只有明确丢失或内容一致的归档任务才进入数据库复核。
func (r *Recovery) checkPublication(ctx context.Context, item outbox.Publication) bool {
	task := queue.Task{OutboxID: item.ID.String(), DeliveryID: item.DeliveryID.String(), Generation: item.Generation}
	log := r.logger.With("recovery", "pending", "delivery_id", task.DeliveryID, "outbox_id", task.OutboxID, "generation", task.Generation)

	queryCtx, cancel := context.WithTimeout(ctx, redisTimeout)
	info, err := inspection.New(queryCtx, r.redis).GetTaskInfo(queue.QueueName, task.OutboxID)
	if queryCtx.Err() != nil {
		err = queryCtx.Err()
	}
	cancel()
	if ctx.Err() != nil {
		return false
	}

	reason := "missing"
	switch {
	case errors.Is(err, asynq.ErrQueueNotFound), errors.Is(err, asynq.ErrTaskNotFound):
		// 仅采用 Inspector 明确返回的不存在错误，网络故障不能作为补发依据。
	case err != nil:
		log.Error("无法核查队列任务", "result", "inspection_failed", "timeout", errors.Is(err, context.DeadlineExceeded))
		return false
	case !inspection.Matches(task, info):
		log.Warn("队列任务与调度记录不符", "result", "mismatch")
		return false
	case info.State == asynq.TaskStateArchived:
		reason = "archived"
	case info.State == asynq.TaskStatePending || info.State == asynq.TaskStateActive ||
		info.State == asynq.TaskStateScheduled || info.State == asynq.TaskStateRetry:
		log.Debug("队列仍持有任务", "result", "skip", "state", info.State)
		return false
	default:
		log.Warn("无法确认队列任务状态", "result", "unexpected_state", "state", info.State)
		return false
	}

	writeCtx, cancelWrite := context.WithTimeout(ctx, dbTimeout)
	defer cancelWrite()
	changed, err := outbox.ResetPublication(writeCtx, r.pool, item)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("重置发布记录失败", "result", "reset_failed", "timeout", errors.Is(err, context.DeadlineExceeded))
		}
		return false
	}
	if changed {
		r.metrics.Recover("pending")
		log.Info("已恢复待发布任务", "result", "ready", "reason", reason)
	} else {
		log.Debug("投递或发布状态已变化，跳过补发", "result", "skipped")
	}
	return changed
}
