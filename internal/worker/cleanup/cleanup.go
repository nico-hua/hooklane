// Package cleanup 定期统计或清理已成功投递的历史 Outbox，不参与投递调度。
package cleanup

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/outbox"
)

const (
	sqlTimeout = 10 * time.Second
	batchPause = 100 * time.Millisecond
)

// Config 限制单个 Worker 的清理频率和写入量。预演只做一次候选计数。
type Config struct {
	DryRun     bool
	Retention  time.Duration
	Interval   time.Duration
	BatchSize  int
	MaxBatches int
}

// Validate 限制误配置导致的过早删除、密集扫描和大事务。
func (c Config) Validate() error {
	switch {
	case c.Retention < time.Hour || c.Retention > 87600*time.Hour:
		return errors.New("OUTBOX_RETENTION_DURATION 必须在 1h 到 87600h 之间")
	case c.Interval < time.Minute || c.Interval > 24*time.Hour:
		return errors.New("OUTBOX_CLEANUP_INTERVAL 必须在 1m 到 24h 之间")
	case c.BatchSize < 1 || c.BatchSize > 1000:
		return errors.New("OUTBOX_CLEANUP_BATCH_SIZE 必须在 1 到 1000 之间")
	case c.MaxBatches < 1 || c.MaxBatches > 100:
		return errors.New("OUTBOX_CLEANUP_MAX_BATCHES 必须在 1 到 100 之间")
	}
	return nil
}

// Result 的候选数仅在预演中统计，批次数和删除数只包含已提交且非空的批次。
type Result struct {
	Cutoff     time.Time
	Candidates int64
	Batches    int
	Deleted    int64
}

// Cleaner 借用进程的数据库连接池和指标，同一实例不并发执行多轮清理。
type Cleaner struct {
	pool    *pgxpool.Pool
	cfg     Config
	logger  *slog.Logger
	metrics *metrics.Worker
	running sync.Mutex
}

// New 在启动前校验配置和依赖，连接池由 Worker 在循环退出后关闭。
func New(pool *pgxpool.Pool, cfg Config, logger *slog.Logger, m *metrics.Worker) (*Cleaner, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if pool == nil || logger == nil {
		return nil, errors.New("Outbox 清理缺少数据库连接池或日志记录器")
	}
	return &Cleaner{pool: pool, cfg: cfg, logger: logger, metrics: m}, nil
}

// Run 启动时立即执行，成功或失败后均等待完整间隔。停机信号同时取消 SQL 和批间等待。
func (c *Cleaner) Run(ctx context.Context) {
	for ctx.Err() == nil {
		// RunOnce 已记录异常，故障只中止当前轮次。
		_, _ = c.RunOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.cfg.Interval):
		}
	}
}

// RunOnce 固定本轮截止时间。后续批次失败时保留已提交进度，停机取消不计入清理故障。
func (c *Cleaner) RunOnce(ctx context.Context) (result Result, err error) {
	if !c.running.TryLock() {
		return result, errors.New("Outbox 清理正在执行")
	}
	defer c.running.Unlock()
	started := time.Now()
	// 在所有返回路径统一记录本轮数据，不在日志中暴露原始数据库错误。
	defer func() {
		c.report(ctx, result, time.Since(started), err)
	}()
	dbCtx, cancel := context.WithTimeout(ctx, sqlTimeout)
	result.Cutoff, err = outbox.CleanupCutoff(dbCtx, c.pool, c.cfg.Retention)
	cancel()
	if err != nil {
		return result, err
	}
	if c.cfg.DryRun {
		dbCtx, cancel := context.WithTimeout(ctx, sqlTimeout)
		defer cancel()
		result.Candidates, err = outbox.CountExpiredOutboxes(dbCtx, c.pool, result.Cutoff)
		return result, err
	}

	for result.Batches < c.cfg.MaxBatches {
		if result.Batches > 0 {
			select {
			case <-ctx.Done():
				return result, ctx.Err()
			case <-time.After(batchPause):
			}
		}
		dbCtx, cancel := context.WithTimeout(ctx, sqlTimeout)
		n, err := outbox.DeleteExpiredOutboxes(dbCtx, c.pool, result.Cutoff, c.cfg.BatchSize)
		cancel()
		if err != nil {
			return result, err
		}
		if n > 0 {
			result.Batches++
			result.Deleted += n
			c.metrics.CleanupDeleted(n)
		}
		if n < int64(c.cfg.BatchSize) {
			break
		}
	}
	return result, nil
}

// report 区分主动停机和单次 SQL 超时，只输出可排障的阶段、SQLSTATE 及汇总数据。
func (c *Cleaner) report(ctx context.Context, result Result, elapsed time.Duration, err error) {
	mode := "delete"
	if c.cfg.DryRun {
		mode = "dry_run"
	}
	log := c.logger.With("mode", mode, "cutoff", result.Cutoff, "batches", result.Batches,
		"deleted", result.Deleted, "duration", elapsed)
	if c.cfg.DryRun {
		log = log.With("candidates", result.Candidates)
	}
	canceled := err != nil && ctx.Err() != nil && errors.Is(err, ctx.Err())
	c.metrics.CleanupFinished(elapsed, err != nil && !canceled)
	switch {
	case canceled:
		log.InfoContext(ctx, "Outbox 清理已取消")
	case err != nil:
		stage := mode
		if result.Cutoff.IsZero() {
			stage = "cutoff"
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			log = log.With("sqlstate", pgErr.Code)
		}
		log.ErrorContext(ctx, "Outbox 清理失败", "stage", stage, "timeout", errors.Is(err, context.DeadlineExceeded))
	default:
		log.InfoContext(ctx, "Outbox 清理完成")
	}
}
