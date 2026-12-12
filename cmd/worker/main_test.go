package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"
)

// TestRunRequiresExecutor 验证正式入口未注入执行器时，即使显式开启消费也会拒绝启动。
func TestRunRequiresExecutor(t *testing.T) {
	workerEnv(t)
	logger := slog.New(slog.DiscardHandler)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	t.Setenv("DELIVERY_CONSUMER_ENABLED", "true")
	for _, enabled := range []string{"true", "false"} {
		t.Setenv("OUTBOX_RELAY_ENABLED", enabled)
		if err := run(ctx, logger, nil); err == nil || !strings.Contains(err.Error(), "执行器") {
			t.Errorf("Relay 开关为 %s 时未在启动前拒绝缺失执行器的配置", enabled)
		}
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
