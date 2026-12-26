package outbox

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/outbox/repo"
)

// CleanupCutoff 使用数据库时钟计算本轮统一边界，按实际经过的时长计算，不按本地日历天换算。
func CleanupCutoff(ctx context.Context, pool *pgxpool.Pool, retention time.Duration) (time.Time, error) {
	cutoff, err := repo.New(pool).OutboxCleanupCutoff(ctx, pgtype.Interval{
		Microseconds: retention.Microseconds(), Valid: true,
	})
	return cutoff.Time, err
}

// CountExpiredOutboxes 只读统计截止时间之前的全部候选，不加行锁，也不受实际清理批次上限影响。
func CountExpiredOutboxes(ctx context.Context, pool *pgxpool.Pool, cutoff time.Time) (int64, error) {
	return repo.New(pool).CountExpiredOutboxes(ctx, pgtype.Timestamptz{Time: cutoff, Valid: true})
}

// DeleteExpiredOutboxes 在连接池上执行单条语句，选行、加锁和删除共用一个隐式事务，成功返回时该批已提交。
func DeleteExpiredOutboxes(ctx context.Context, pool *pgxpool.Pool, cutoff time.Time, limit int) (int64, error) {
	return repo.New(pool).DeleteExpiredOutboxes(ctx, repo.DeleteExpiredOutboxesParams{
		Cutoff: pgtype.Timestamptz{Time: cutoff, Valid: true}, BatchSize: int32(limit),
	})
}
