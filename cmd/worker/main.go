// Hooklane Worker 管理 Outbox Relay 和可选的投递消费者。
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/nico-hua/hooklane/database/postgres"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/outbox"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/worker"
)

// main 监听退出信号。正式投递执行器接入前，保持消费者关闭。
func main() {
	// 拒绝未知选项，避免旧的运维命令意外启动常驻进程。
	flag.Parse()
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, logger, nil)
	stop()
	if err != nil {
		logger.Error("Worker 退出", "error", err)
		os.Exit(1)
	}
	logger.Info("Worker 已停止")
}

// run 按启用的组件装配依赖，启动失败或在途任务全部退出后释放连接池。
func run(ctx context.Context, logger *slog.Logger, executor worker.Executor) (err error) {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if !cfg.relayEnabled && !cfg.consumerEnabled {
		return errors.New("Worker 至少需要启用 Relay 或消费者")
	}
	if cfg.consumerEnabled && executor == nil {
		return errors.New("尚未装配投递执行器，无法启用消费者")
	}

	pool, err := postgres.OpenPool(ctx, cfg.db)
	if err != nil {
		return err
	}
	defer pool.Close()

	var relay *outbox.Relay
	if cfg.relayEnabled {
		client := queue.NewClient(cfg.redis, cfg.relay.PublishTimeout)
		// 保留启动错误，同时避免将客户端关闭错误中的连接参数写入日志。
		defer func() {
			if closeErr := client.Close(); closeErr != nil {
				err = errors.Join(err, errors.New("关闭 Asynq 客户端失败"))
			}
		}()
		relay, err = outbox.NewRelay(pool, client, cfg.relay, logger)
		if err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		return nil
	}

	var consumer *queue.Server
	if cfg.consumerEnabled {
		handler, err := worker.NewHandler(eventdeliveries.NewService(pool), executor, cfg.leaseDuration, cfg.taskTimeout, logger)
		if err != nil {
			return err
		}
		consumer, err = queue.NewServer(cfg.redis, cfg.concurrency, cfg.taskTimeout, handler)
		if err != nil {
			return err
		}
		if err := consumer.Start(); err != nil {
			consumer.Shutdown()
			return err
		}
		logger.Info("投递消费者已启动", "concurrency", cfg.concurrency)
	}

	var wg sync.WaitGroup
	if relay != nil {
		logger.Info("Outbox Relay 启动", "batch_size", cfg.relay.BatchSize, "concurrency", cfg.relay.PublishConcurrency)
		// Relay 自行响应退出信号并限时排空，与消费者的停机过程并行。
		wg.Go(func() {
			relay.Run(ctx)
		})
	}
	<-ctx.Done()
	if consumer != nil {
		consumer.Stop()
		consumer.Shutdown()
	}
	wg.Wait()
	return nil
}
