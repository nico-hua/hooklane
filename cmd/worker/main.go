// Hooklane Worker 运行 Outbox Relay，把已提交的投递任务发布到 Asynq。
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/database/postgres"
	"github.com/nico-hua/hooklane/internal/outbox"
	"github.com/nico-hua/hooklane/internal/queue"
)

// main 将退出信号传给 Relay，在资源释放后报告 Worker 退出状态。
func main() {
	inspect := flag.Bool("inspect", false, "仅查看 delivery 队列及最多五条待处理任务")
	flag.Parse()
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, logger, *inspect)
	stop()
	if err != nil {
		logger.Error("Worker 退出", "error", err)
		os.Exit(1)
	}
	if !*inspect {
		logger.Info("Worker 已停止")
	}
}

// run 独立持有数据库连接池和队列客户端，在 Relay 限时排空在途任务后依次关闭。
func run(ctx context.Context, logger *slog.Logger, inspect bool) (err error) {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var pool *pgxpool.Pool
	if !inspect {
		pool, err = postgres.OpenPool(ctx, cfg.db)
		if err != nil {
			return err
		}
		defer pool.Close()
	}
	client := queue.NewClient(cfg.redis, cfg.relay.PublishTimeout)
	// 保留启动错误，同时避免将客户端关闭错误中的连接参数写入日志。
	defer func() {
		if closeErr := client.Close(); closeErr != nil {
			err = errors.Join(err, errors.New("关闭 Asynq 客户端失败"))
		}
	}()
	if inspect {
		return client.Inspect(ctx, logger)
	}
	relay, err := outbox.NewRelay(pool, client, cfg.relay, logger)
	if err != nil {
		return err
	}
	logger.Info("Outbox Relay 启动", "batch_size", cfg.relay.BatchSize, "concurrency", cfg.relay.PublishConcurrency)
	relay.Run(ctx)
	return nil
}
