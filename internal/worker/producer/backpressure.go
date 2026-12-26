package producer

import "context"

// claimLimit 在数据库操作之前采样。多个 Relay 之间不预留容量，水位是软上限。
func (r *Relay) claimLimit(ctx context.Context) (int, error) {
	pending, err := r.publisher.Pending(ctx)
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if err != nil {
		// 检查失败只跳过本轮，已触发的高水位暂停仍须等到低水位才能解除。
		if !r.inspectionFailed {
			r.logger.Warn("无法查询投递队列，暂停领取并退避")
			r.inspectionFailed = true
		}
		return 0, err
	}
	if r.inspectionFailed {
		r.logger.Info("投递队列查询已恢复", "pending", pending)
		r.inspectionFailed = false
	}
	if r.paused {
		if pending > r.cfg.QueueLowWatermark {
			return 0, nil
		}
		r.paused = false
		r.metrics.SetPaused(false)
		r.logger.Info("投递队列降至低水位，恢复领取", "pending", pending, "low", r.cfg.QueueLowWatermark)
	} else if pending >= r.cfg.QueueHighWatermark {
		r.paused = true
		r.metrics.SetPaused(true)
		r.logger.Info("投递队列达到高水位，暂停领取", "pending", pending, "high", r.cfg.QueueHighWatermark)
		return 0, nil
	}
	return min(r.cfg.BatchSize, r.cfg.PublishConcurrency, r.cfg.QueueHighWatermark-pending), nil
}
