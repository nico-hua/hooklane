package outbox

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	deliveryrepo "github.com/nico-hua/hooklane/internal/event_deliveries/repo"
	"github.com/nico-hua/hooklane/internal/outbox/repo"
)

// Publication 是检查队列前的发布快照。保留版本和扫描截止时间，供回写复核及下次翻页使用。
type Publication struct {
	ID, DeliveryID          pgtype.UUID
	Generation              int32
	TraceParent, TraceState string
	publishedAt, cutoff     pgtype.Timestamptz
	attempts                int32
}

// ListPendingPublications 按发布时间和 ID 从上一条快照之后读取一批，零值表示开始新一轮扫描。
func ListPendingPublications(ctx context.Context, pool *pgxpool.Pool, after Publication, timeout time.Duration, limit int) ([]Publication, error) {
	rows, err := repo.New(pool).ListPendingPublications(ctx, repo.ListPendingPublicationsParams{
		AfterID: after.ID, AfterTime: after.publishedAt, Cutoff: after.cutoff,
		PendingTimeout: pgtype.Interval{Microseconds: timeout.Microseconds(), Valid: true},
		BatchSize:      int32(limit),
	})
	if err != nil {
		return nil, err
	}
	items := make([]Publication, len(rows))
	for i, row := range rows {
		items[i] = Publication{
			ID: row.ID, DeliveryID: row.DeliveryID, Generation: row.Generation,
			TraceParent: row.TraceParent, TraceState: row.TraceState,
			publishedAt: row.PublishedAt, cutoff: row.ScanCutoff, attempts: row.PublishAttempts,
		}
	}
	return items, nil
}

// ResetPublication 只重置检查时看到的发布版本。消费者先取得执行权或其他实例已经补发时返回 false。
func ResetPublication(ctx context.Context, pool *pgxpool.Pool, item Publication) (bool, error) {
	var changed bool
	// 先锁定同代 pending 投递，再用条件更新锁定并核实 Outbox，事务内不访问队列。
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := deliveryrepo.New(tx).LockPendingDelivery(ctx, deliveryrepo.LockPendingDeliveryParams{
			ID: item.DeliveryID, Generation: item.Generation,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		n, err := repo.New(tx).ResetPublishedOutbox(ctx, repo.ResetPublishedOutboxParams{
			ID: item.ID, DeliveryID: item.DeliveryID, Generation: item.Generation,
			PublishedAt: item.publishedAt, PublishAttempts: item.attempts,
		})
		changed = n == 1
		return err
	})
	return changed && err == nil, err
}
