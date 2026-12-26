// Hooklane API 提供 HTTP 接口并管理共享数据库连接池。
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nico-hua/hooklane/api"
	"github.com/nico-hua/hooklane/database/postgres"
	"github.com/nico-hua/hooklane/internal/api_keys"
	"github.com/nico-hua/hooklane/internal/auth"
	"github.com/nico-hua/hooklane/internal/circuitbreaker"
	"github.com/nico-hua/hooklane/internal/endpoints"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/events"
	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/organisation_invites"
	"github.com/nico-hua/hooklane/internal/organisation_members"
	"github.com/nico-hua/hooklane/internal/organisations"
	"github.com/nico-hua/hooklane/internal/projects"
	"github.com/nico-hua/hooklane/internal/subscriptions"
	"github.com/nico-hua/hooklane/internal/tracing"
	"github.com/nico-hua/hooklane/internal/users"
)

// main 接收退出信号并在资源释放后报告进程退出状态。
func main() {
	logger := slog.New(tracing.WithTrace(slog.NewJSONHandler(os.Stderr, nil)))
	slog.SetDefault(logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, logger)
	stop()
	if err != nil {
		logger.Error("API 退出", "error", err)
		os.Exit(1)
	}
}

// run 装配连接池和 HTTP 服务，在 HTTP 请求排空后释放连接池。
func run(ctx context.Context, logger *slog.Logger) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	provider := tracing.Init(ctx, cfg.tracing, "hooklane-api", logger)
	defer tracing.Shutdown(ctx, provider, logger)
	pool, err := postgres.OpenPool(ctx, cfg.db)
	if err != nil {
		return err
	}
	defer pool.Close()
	gin.SetMode(gin.ReleaseMode)
	accounts, err := auth.NewService(users.NewService(pool), cfg.signingKey)
	if err != nil {
		return err
	}
	rdb := cfg.redis.NewClient()
	// 仅查询已启用端点的熔断状态时访问 Redis，HTTP 排空后释放连接。
	defer func() {
		if err := rdb.Close(); err != nil {
			logger.Warn("关闭熔断查询连接失败")
		}
	}()
	telemetry := metrics.NewAPI()
	router := api.NewRouter(api.Dependencies{
		Pool: pool, Logger: logger, Auth: accounts,
		Metrics:       telemetry,
		Organisations: organisations.NewService(pool),
		Members:       organisationmembers.NewService(pool),
		Invites:       organisationinvites.NewService(pool),
		Projects:      projects.NewService(pool),
		Endpoints:     endpoints.NewService(pool, cfg.secrets, circuitbreaker.NewReader(rdb)),
		Subscriptions: subscriptions.NewService(pool),
		APIKeys:       apikeys.NewService(pool),
		Events:        events.NewService(pool, telemetry),
		Deliveries:    eventdeliveries.NewService(pool),
	})
	server := &http.Server{
		Addr:              cfg.httpAddr,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", server.Addr)
	if err != nil {
		return fmt.Errorf("监听 HTTP 地址: %w", err)
	}
	done := make(chan struct{})
	var serveErr error
	// Serve 接管监听器，关闭 done 后主流程可以读取退出原因。
	go func() {
		serveErr = server.Serve(listener)
		close(done)
	}()
	logger.Info("API 开始监听", "addr", listener.Addr().String())
	select {
	case <-done:
	case <-ctx.Done():
	}
	logger.Info("正在排空 HTTP 请求")
	drainCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err = server.Shutdown(drainCtx)
	if err != nil {
		err = errors.Join(err, server.Close())
	}
	<-done
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, fmt.Errorf("HTTP 服务停止: %w", serveErr))
	}
	return err
}
