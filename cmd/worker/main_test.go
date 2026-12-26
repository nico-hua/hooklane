package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/worker/consumer"
)

// TestRunRequiresExecutor 验证缺少执行器工厂时，即使显式开启消费也会拒绝启动。
func TestRunRequiresExecutor(t *testing.T) {
	workerEnv(t)
	logger := slog.New(slog.DiscardHandler)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	enableConsumer(t)
	for _, enabled := range []string{"true", "false"} {
		t.Setenv("OUTBOX_RELAY_ENABLED", enabled)
		if err := run(ctx, logger, nil); err == nil || !strings.Contains(err.Error(), "执行器") {
			t.Errorf("Relay 开关为 %s 时未在启动前拒绝缺失执行器的配置", enabled)
		}
	}
}

// TestRunHTTPExecutor 在连接队列前取消进程，验证正式执行器可以装配，注入空执行器仍被拒绝并释放资源。
func TestRunHTTPExecutor(t *testing.T) {
	workerEnv(t)
	enableConsumer(t)
	logger := slog.New(slog.DiscardHandler)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, enabled := range []string{"true", "false"} {
		t.Setenv("OUTBOX_RELAY_ENABLED", enabled)
		if err := run(ctx, logger, newHTTPExecutor); err != nil {
			t.Fatal(err)
		}
	}
	closed := false
	// 模拟初始化中途未取得可用执行器的情况。
	err := run(ctx, logger, func(*eventdeliveries.Service, config, *metrics.Worker) (consumer.Executor, func() error) {
		// 即使 Handler 构建失败，也应清理已经分配的资源。
		return nil, func() error { closed = true; return nil }
	})
	if err == nil || !strings.Contains(err.Error(), "执行器") || !closed {
		t.Fatal("空执行器未被拒绝或启动失败后未清理资源")
	}
}

// TestRunRequiresComponent 防止所有后台组件都关闭时 Worker 无声空转。
func TestRunRequiresComponent(t *testing.T) {
	workerEnv(t)
	t.Setenv("OUTBOX_RELAY_ENABLED", "false")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := run(ctx, slog.New(slog.DiscardHandler), nil)
	if err == nil || !strings.Contains(err.Error(), "至少需要启用") {
		t.Fatal("未拒绝没有启用任何后台组件的配置")
	}
}

// TestRunCleanupOnly 验证仅启用清理也能装配进程，无需投递执行器或 Redis 连接。
func TestRunCleanupOnly(t *testing.T) {
	workerEnv(t)
	t.Setenv("OUTBOX_RELAY_ENABLED", "false")
	t.Setenv("OUTBOX_CLEANUP_ENABLED", "true")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := run(ctx, slog.New(slog.DiscardHandler), nil); err != nil {
		t.Fatal(err)
	}
}

// TestRunRecoveryOnly 验证仅开启故障恢复时不需要执行器，启动阶段收到退出信号也能正常释放资源。
func TestRunRecoveryOnly(t *testing.T) {
	workerEnv(t)
	t.Setenv("OUTBOX_RELAY_ENABLED", "false")
	t.Setenv("DELIVERY_RECOVERY_ENABLED", "true")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := run(ctx, slog.New(slog.DiscardHandler), nil); err != nil {
		t.Fatal(err)
	}
}
