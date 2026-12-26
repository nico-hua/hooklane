// Hooklane Worker 按配置管理 Outbox Relay、投递消费者、重试调度、故障恢复和历史清理。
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
	"time"

	"github.com/nico-hua/hooklane/database/postgres"
	"github.com/nico-hua/hooklane/internal/circuitbreaker"
	"github.com/nico-hua/hooklane/internal/concurrency"
	"github.com/nico-hua/hooklane/internal/dispatcher"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/ratelimit"
	"github.com/nico-hua/hooklane/internal/tracing"
	"github.com/nico-hua/hooklane/internal/worker/cleanup"
	"github.com/nico-hua/hooklane/internal/worker/consumer"
	"github.com/nico-hua/hooklane/internal/worker/executor"
	"github.com/nico-hua/hooklane/internal/worker/producer"
	"github.com/nico-hua/hooklane/internal/worker/recovery"
	"github.com/nico-hua/hooklane/internal/worker/retry"
)

// main 监听退出信号，只有显式开启消费时才装配真实 HTTP 执行器。
func main() {
	// 拒绝未知选项，避免旧的运维命令意外启动常驻进程。
	flag.Parse()
	logger := slog.New(tracing.WithTrace(slog.NewJSONHandler(os.Stderr, nil)))
	slog.SetDefault(logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, logger, newHTTPExecutor)
	stop()
	if err != nil {
		logger.Error("Worker 退出", "error", err)
		os.Exit(1)
	}
	logger.Info("Worker 已停止")
}

type executorFactory func(*eventdeliveries.Service, config, *metrics.Worker) (consumer.Executor, func() error)

// newHTTPExecutor 为消费协程创建 HTTP 连接池，并发控制、限流与熔断共用同一个 Redis 连接池。
func newHTTPExecutor(service *eventdeliveries.Service, cfg config, m *metrics.Worker) (consumer.Executor, func() error) {
	client := dispatcher.New(cfg.httpTimeout, cfg.responseMaxBytes)
	rdb := cfg.redis.NewClient()
	// 许可从领取后开始计时，覆盖整个任务期限，并为取消和结果回写留出余量。
	slots := concurrency.New(rdb, cfg.organisationMax, cfg.taskTimeout+5*time.Second)
	// 在消费者完全排空后释放连接，启动中途失败也走同一路径。
	return executor.New(service, client, cfg.secrets, ratelimit.New(rdb), circuitbreaker.New(rdb, cfg.breaker).WithMetrics(m), slots), func() error {
		client.CloseIdleConnections()
		return rdb.Close()
	}
}

// run 按启用的组件装配依赖，启动失败或在途任务全部退出后释放连接池。
func run(ctx context.Context, logger *slog.Logger, buildExecutor executorFactory) (err error) {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	needsQueue := cfg.relayEnabled || cfg.consumerEnabled || cfg.recoveryEnabled
	if !needsQueue && !cfg.cleanupEnabled {
		return errors.New("Worker 至少需要启用 Relay、消费者、故障恢复或 Outbox 清理中的一项")
	}
	if cfg.consumerEnabled && buildExecutor == nil {
		return errors.New("尚未装配投递执行器，无法启用消费者")
	}

	provider := tracing.Init(ctx, cfg.tracing, "hooklane-worker", logger)
	defer tracing.Shutdown(ctx, provider, logger)
	pool, err := postgres.OpenPool(ctx, cfg.db)
	if err != nil {
		return err
	}
	defer pool.Close()

	m := metrics.NewWorker()
	var cleaner *cleanup.Cleaner
	if cfg.cleanupEnabled {
		cleaner, err = cleanup.New(pool, cfg.cleanup, logger, m)
		if err != nil {
			return err
		}
	}
	// 单独运行清理时不创建 Asynq 客户端，也不轮询 Redis。
	var client *producer.Client
	if needsQueue {
		client = producer.NewClient(cfg.redis, cfg.relay.PublishTimeout)
		// 保留启动错误，同时避免将客户端关闭错误中的连接参数写入日志。
		defer func() {
			if closeErr := client.Close(); closeErr != nil {
				err = errors.Join(err, errors.New("关闭 Asynq 客户端失败"))
			}
		}()
	}
	var relay *producer.Relay
	if cfg.relayEnabled {
		relay, err = producer.NewRelay(pool, client, cfg.relay, logger)
		if err != nil {
			return err
		}
		relay.WithMetrics(m)
	}
	var recoveryService *recovery.Recovery
	if cfg.recoveryEnabled {
		recoveryService, err = recovery.New(pool, cfg.redis, cfg.recovery, logger)
		if err != nil {
			return err
		}
		recoveryService.WithMetrics(m)
		// 启动失败或扫描协程退出后，关闭故障恢复独立使用的 Redis 连接。
		defer func() {
			if closeErr := recoveryService.Close(); closeErr != nil {
				err = errors.Join(err, errors.New("关闭故障恢复 Redis 客户端失败"))
			}
		}()
	}
	var server *consumer.Server
	var scheduler *retry.Scheduler
	if cfg.consumerEnabled {
		service, err := eventdeliveries.NewServiceWithRetry(pool, cfg.retryPolicy, logger)
		if err != nil {
			return err
		}
		service = service.WithMetrics(m)
		// 关闭自动重试只影响新失败，已持久化的排期仍由消费者按时推进。
		scheduler, err = retry.New(service, cfg.retryScan, logger)
		if err != nil {
			return err
		}
		exec, closeExecutor := buildExecutor(service, cfg, m)
		if closeExecutor != nil {
			// 关闭错误仅记录资源名称，避免连接参数进入日志。
			defer func() {
				if closeErr := closeExecutor(); closeErr != nil {
					err = errors.Join(err, errors.New("关闭投递执行器连接失败"))
				}
			}()
		}
		handler, err := consumer.NewHandler(service, exec, cfg.leaseDuration, cfg.taskTimeout, logger)
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		server, err = consumer.NewServer(cfg.redis, cfg.concurrency, cfg.taskTimeout, handler.WithMetrics(m))
		if err != nil {
			return err
		}
		if err := server.Start(); err != nil {
			server.Shutdown()
			return err
		}
		logger.Info("投递消费者已启动", "concurrency", cfg.concurrency)
	} else if ctx.Err() != nil {
		return nil
	}

	var wg sync.WaitGroup
	// 监控监听和采样独立运行，关闭连接池前必须等待它们退出。
	wg.Go(func() { runMetrics(ctx, cfg.metricsAddr, m.Handler(), logger) })
	if client != nil {
		// 采样失败只影响观测结果，发布和消费不等待采样。
		wg.Go(func() { producer.SampleQueues(ctx, pool, client, m, logger) })
	}
	if cleaner != nil {
		logger.Info("Outbox 历史清理启动", "dry_run", cfg.cleanup.DryRun, "retention", cfg.cleanup.Retention,
			"interval", cfg.cleanup.Interval, "batch_size", cfg.cleanup.BatchSize, "max_batches", cfg.cleanup.MaxBatches)
		// 与其他组件共用退出信号，等待清理循环返回后再释放连接池。
		wg.Go(func() { cleaner.Run(ctx) })
	}
	if scheduler != nil {
		logger.Info("投递重试调度启动", "new_retries_enabled", cfg.retryPolicy.Enabled,
			"max_retries", cfg.retryPolicy.MaxRetries, "interval", cfg.retryScan.Interval, "batch_size", cfg.retryScan.BatchSize)
		// 退出信号取消扫描和在途事务，等待调度循环退出后才允许关闭连接池。
		wg.Go(func() { scheduler.Run(ctx) })
	}
	if relay != nil {
		logger.Info("Outbox Relay 启动", "batch_size", cfg.relay.BatchSize, "concurrency", cfg.relay.PublishConcurrency,
			"queue_high_watermark", cfg.relay.QueueHighWatermark, "queue_low_watermark", cfg.relay.QueueLowWatermark)
		// Relay 自行响应退出信号并限时排空，与消费者的停机过程并行。
		wg.Go(func() {
			relay.Run(ctx)
		})
	}
	if recoveryService != nil {
		logger.Info("投递故障恢复启动", "interval", cfg.recovery.Interval, "batch_size", cfg.recovery.BatchSize, "pending_timeout", cfg.recovery.PendingTimeout)
		// 与 Relay 共用进程退出信号，等待两条恢复流程结束后才能释放连接池。
		wg.Go(func() {
			recoveryService.Run(ctx)
		})
	}
	<-ctx.Done()
	if server != nil {
		server.Stop()
		server.Shutdown()
	}
	wg.Wait()
	return nil
}
