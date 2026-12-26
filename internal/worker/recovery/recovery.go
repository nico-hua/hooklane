// Package recovery 核查丢失的队列任务并回收已过期的执行租约，所有补发统一交给 Relay。
package recovery

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/outbox"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/redis/go-redis/v9"
)

const (
	dbTimeout    = 3 * time.Second
	redisTimeout = 2 * time.Second
)

// Config 限制两个扫描循环的间隔、每批上限和首次核查发布结果前的等待时间。
type Config struct {
	Interval       time.Duration
	BatchSize      int
	PendingTimeout time.Duration
}

// Validate 防止高频空转、超大事务和错误的待检查时间窗口。
func (c Config) Validate() error {
	switch {
	case c.Interval < time.Millisecond || c.Interval > time.Hour:
		return errors.New("DELIVERY_RECOVERY_INTERVAL 必须在 1ms 到 1h 之间")
	case c.BatchSize < 1 || c.BatchSize > 500:
		return errors.New("DELIVERY_RECOVERY_BATCH_SIZE 必须在 1 到 500 之间")
	case c.PendingTimeout < time.Millisecond || c.PendingTimeout > 30*24*time.Hour:
		return errors.New("DELIVERY_PENDING_TIMEOUT 必须在 1ms 到 720h 之间")
	}
	return nil
}

// Recovery 由 Worker 持有，借用 PostgreSQL 连接池，独立持有只用于核查的 Redis 连接。
type Recovery struct {
	metrics    *metrics.Worker
	pool       *pgxpool.Pool
	deliveries *eventdeliveries.Service
	redis      *redis.Client
	cfg        Config
	logger     *slog.Logger

	pendingMu sync.Mutex
	after     outbox.Publication
}

// New 初始化故障恢复组件，首次核查才连接 Redis，队列离线时仍能回收执行租约。
func New(pool *pgxpool.Pool, cfg queue.Config, scan Config, logger *slog.Logger) (*Recovery, error) {
	if err := scan.Validate(); err != nil {
		return nil, err
	}
	if pool == nil || logger == nil {
		return nil, errors.New("故障恢复缺少数据库连接池或日志记录器")
	}
	client := redis.NewClient(&redis.Options{
		Addr: cfg.Addr, Password: cfg.Password, DB: cfg.DB,
		MaxRetries: -1, ContextTimeoutEnabled: true,
		DialTimeout: redisTimeout, ReadTimeout: redisTimeout,
		WriteTimeout: redisTimeout, PoolTimeout: redisTimeout,
	})
	return &Recovery{pool: pool, deliveries: eventdeliveries.NewService(pool), redis: client, cfg: scan, logger: logger}, nil
}

// WithMetrics 在扫描启动前为两种恢复流程注入同一组进程指标。
func (r *Recovery) WithMetrics(m *metrics.Worker) *Recovery {
	r.metrics = m
	r.deliveries = r.deliveries.WithMetrics(m)
	return r
}

// Close 在两个扫描循环都退出后由 Worker 关闭检查连接池。
func (r *Recovery) Close() error {
	return r.redis.Close()
}

// Run 启动两个独立的串行扫描循环，取消时等待各自的在途操作退出。
func (r *Recovery) Run(ctx context.Context) {
	var wg sync.WaitGroup
	// 队列查询较慢时不占用执行租约恢复的调度协程。
	wg.Go(func() { r.loop(ctx, "pending", r.RecoverPending) })
	// 租约恢复仅依赖 PostgreSQL。
	wg.Go(func() { r.loop(ctx, "processing", r.RecoverProcessing) })
	wg.Wait()
}

// loop 立即检查一批，每批结束后再计时，单次故障不终止后续扫描。
func (r *Recovery) loop(ctx context.Context, kind string, scan func(context.Context) (int, error)) {
	for ctx.Err() == nil {
		count, err := scan(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.logger.Error("故障恢复扫描失败", "recovery", kind, "result", "scan_failed", "recovered", count, "timeout", errors.Is(err, context.DeadlineExceeded))
		}
		timer := time.NewTimer(r.cfg.Interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
