//go:build integration

package tests

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/worker/producer"
)

// TestQueueSampling 验证过期租约和已到期任务进入缓存，未来任务排除，停止采样后多次读取不会查询数据库。
func TestQueueSampling(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	c.publishForRecovery(ctx, t, "sample-published")
	c.createTask(ctx, t, "sample-ready")
	expired := c.createTask(ctx, t, "sample-expired")
	future := c.createTask(ctx, t, "sample-future")
	if _, err := c.pool.Exec(ctx, `UPDATE outbox_events SET status='leased',lock_token=gen_random_uuid(),locked_until=clock_timestamp()-interval '1 minute' WHERE id=$1`, expired); err != nil {
		t.Fatal(err)
	}
	if _, err := c.pool.Exec(ctx, `UPDATE outbox_events SET available_at=clock_timestamp()+interval '1 hour' WHERE id=$1`, future); err != nil {
		t.Fatal(err)
	}
	m := metrics.NewWorker()
	finished := make(chan struct{})
	// 等待首次数据库和队列采样结束，确保释放连接池前采样协程已退出。
	go func() {
		defer close(finished)
		producer.SampleQueues(ctx, c.pool, c.client, m, slog.New(slog.DiscardHandler))
	}()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for metricValue(t, m.Gatherer(), "hooklane_queue_pending") != 1 {
		select {
		case <-ctx.Done():
			t.Fatal("队列样本更新超时")
		case <-ticker.C:
		}
	}
	cancel()
	<-finished
	if _, err := c.pool.Exec(t.Context(), `UPDATE outbox_events SET available_at=now()+interval '2 hours' WHERE status='ready'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if metricValue(t, m.Gatherer(), "hooklane_outbox_ready") != 2 || metricValue(t, m.Gatherer(), "hooklane_outbox_oldest_due_age_seconds") < 60 {
			t.Fatal("积压或最老到期时间未使用上次成功采样")
		}
	}
}
