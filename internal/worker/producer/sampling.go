package producer

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/outbox/repo"
)

// SampleQueues 定时缓存共享积压，采样独立于发布循环，查询故障保留上次成功的值。
func SampleQueues(ctx context.Context, pool *pgxpool.Pool, client *Client, m *metrics.Worker, logger *slog.Logger) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	q := repo.New(pool)
	for ctx.Err() == nil {
		dbCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		stats, err := q.DueBacklog(dbCtx)
		cancel()
		if err == nil {
			m.SampleBacklog(stats.Ready, stats.OldestSeconds)
		} else if ctx.Err() == nil {
			logger.Warn("采样 Outbox 积压失败")
		}
		// Pending 复用 Relay 的 Inspector、连接池和超时，数据库连接已经归还。
		if n, err := client.Pending(ctx); err == nil {
			m.SamplePending(n)
		} else if ctx.Err() == nil {
			logger.Warn("采样投递队列失败")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
