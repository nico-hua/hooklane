package retry

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/nico-hua/hooklane/internal/event_deliveries"
)

// TestSchedulerConfig 校验空依赖、频率和批量边界，避免出现无间隔轮询或无上限事务。
func TestSchedulerConfig(t *testing.T) {
	service := eventdeliveries.NewService(nil)
	logger := slog.New(slog.DiscardHandler)
	for _, cfg := range []Config{{0, 1}, {time.Hour + 1, 1}, {time.Second, 0}, {time.Second, 501}} {
		if _, err := New(service, cfg, logger); err == nil {
			t.Errorf("接受了非法配置 %+v", cfg)
		}
	}
	valid := Config{Interval: time.Millisecond, BatchSize: 500}
	if _, err := New(nil, valid, logger); err == nil {
		t.Fatal("未拒绝空投递服务")
	}
	if _, err := New(service, valid, nil); err == nil {
		t.Fatal("未拒绝空日志记录器")
	}
	scheduler, err := New(service, valid, logger)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// 已取消的启动不得进入首次数据库扫描，实际轮询和退出由集成测试覆盖。
	scheduler.Run(ctx)
}
