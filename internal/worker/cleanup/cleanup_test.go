package cleanup

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestConfigBounds 验证保留期、频率和批量边界，防止负数、过短保留期或过大的删除事务。
func TestConfigBounds(t *testing.T) {
	for _, cfg := range []Config{
		{true, time.Hour, time.Minute, 1, 1},
		{false, 87600 * time.Hour, 24 * time.Hour, 1000, 100},
	} {
		if err := cfg.Validate(); err != nil {
			t.Errorf("拒绝有效配置 %+v: %v", cfg, err)
		}
	}
	for _, cfg := range []Config{
		{true, time.Hour - 1, time.Hour, 1, 1}, {false, 87600*time.Hour + 1, time.Hour, 1, 1},
		{true, time.Hour, time.Minute - 1, 1, 1}, {false, time.Hour, 24*time.Hour + 1, 1, 1},
		{true, time.Hour, time.Hour, 0, 1}, {false, time.Hour, time.Hour, 1001, 1},
		{true, time.Hour, time.Hour, 1, -1}, {false, time.Hour, time.Hour, 1, 101},
	} {
		if err := cfg.Validate(); err == nil {
			t.Errorf("接受了非法配置 %+v", cfg)
		}
	}
}

// TestRunAfterError 用已关闭的连接池模拟数据库故障，虚拟时钟验证首轮立即执行、故障退避和停机取消。
func TestRunAfterError(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), "postgres://localhost:1/test")
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	// 在测试时钟下跨越一小时，不需要依赖真实时间或可用的数据库。
	synctest.Test(t, func(t *testing.T) {
		var buf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&buf, nil))
		cfg := Config{DryRun: true, Retention: 168 * time.Hour, Interval: time.Hour, BatchSize: 500, MaxBatches: 20}
		c, err := New(pool, cfg, logger, nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started := time.Now()
		done := make(chan struct{})
		// 模拟 Worker 持有清理循环，停止后通知测试协程。
		go func() {
			defer close(done)
			c.Run(ctx)
		}()
		synctest.Wait()
		time.Sleep(cfg.Interval)
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("取消后仍在等待扫描周期")
		}
		// 只在日志写入协程退出后读取缓冲区，按两轮实际日志时间核对执行点。
		dec := json.NewDecoder(&buf)
		for _, want := range []time.Time{started, started.Add(cfg.Interval)} {
			var entry struct {
				Time      time.Time
				Msg, Mode string
			}
			if err := dec.Decode(&entry); err != nil || !entry.Time.Equal(want) || entry.Mode != "dry_run" || entry.Msg != "Outbox 清理失败" {
				t.Fatalf("预演应在 %s 记录失败，实际 %+v，错误 %v", want, entry, err)
			}
		}
		if dec.More() {
			t.Fatal("清理故障导致额外扫描")
		}
	})
}
