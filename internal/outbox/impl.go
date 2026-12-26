// Package outbox 在事件事务中保存调度任务，由独立的 Relay 领取并发布已提交的任务。
package outbox

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/outbox/repo"
	"github.com/nico-hua/hooklane/internal/tracing"
)

// CreateBatch 为每条新投递创建首代任务。写入出错或数量不符时，由调用方回滚整个事件事务。
func CreateBatch(ctx context.Context, tx pgx.Tx, deliveryIDs []pgtype.UUID) error {
	const batchSize = 500
	q := repo.New(tx)
	// 同一事件的各个批次共享父上下文，发布和消费时再按投递创建独立的子 Span。
	parent, state := tracing.Inject(ctx)
	for batch := range slices.Chunk(deliveryIDs, batchSize) {
		n, err := q.CreateOutboxEvents(ctx, repo.CreateOutboxEventsParams{
			DeliveryIds: batch, TraceParent: parent, TraceState: state,
		})
		if err != nil {
			return fmt.Errorf("批量创建 Outbox 任务: %w", err)
		}
		if n != int64(len(batch)) {
			return fmt.Errorf("应创建 %d 条 Outbox 任务，实际创建 %d 条", len(batch), n)
		}
	}
	return nil
}
