package recovery

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"
)

// TestConfig 检查有效边界，避免超时和批次大小配置导致扫描空转或长时间持锁。
func TestConfig(t *testing.T) {
	for _, cfg := range []Config{
		{time.Millisecond, 1, time.Millisecond},
		{time.Hour, 500, 30 * 24 * time.Hour},
	} {
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, cfg := range []Config{
		{0, 1, time.Second}, {time.Hour + 1, 1, time.Second},
		{time.Second, 0, time.Second}, {time.Second, 501, time.Second},
		{time.Second, 1, 0}, {time.Second, 1, 30*24*time.Hour + 1},
	} {
		if cfg.Validate() == nil {
			t.Errorf("未拒绝非法配置 %+v", cfg)
		}
	}
}

// TestScanContinues 验证单批扫描失败后会继续执行，取消时不会再扫描。
func TestScanContinues(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	r := &Recovery{cfg: Config{Interval: time.Millisecond}, logger: slog.New(slog.DiscardHandler)}
	calls := 0
	// 首次模拟基础设施故障，第二次在扫描期间触发停机。
	r.loop(ctx, "test", func(context.Context) (int, error) {
		calls++
		if calls == 1 {
			return 0, errors.New("模拟数据库暂时离线")
		}
		cancel()
		return 1, nil
	})
	if calls != 2 || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("故障后应再次扫描并及时退出，实际调用 %d 次，错误 %v", calls, ctx.Err())
	}
}
