//go:build integration

package tests

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/worker/producer"
)

// TestRelayBackpressure 验证真实队列的剩余容量、暂停与自动恢复，以及查询失败时不领取数据库租约。
func TestRelayBackpressure(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cfg := producer.Config{
		PollInterval: 25 * time.Millisecond, BatchSize: 5, PublishConcurrency: 3,
		LeaseDuration: 30 * time.Second, PublishTimeout: 3 * time.Second,
		QueueHighWatermark: 4, QueueLowWatermark: 2,
	}
	relay, err := producer.NewRelay(c.pool, c.client, cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	m := metrics.NewWorker()
	relay.WithMetrics(m)
	for i := range 7 {
		c.createTask(ctx, t, fmt.Sprintf("watermark-%d", i))
	}
	// 只有实际领取的记录才能消耗发布次数，背压暂停时不应修改待发布任务。
	check := func(want int) {
		t.Helper()
		var ready int
		err := c.pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE status='ready'
			AND lock_token IS NULL AND locked_until IS NULL AND publish_attempts=0`).Scan(&ready)
		if err != nil || ready != want {
			t.Fatalf("预期保留 %d 条未领取任务，实际 %d，错误 %v", want, ready, err)
		}
	}
	// 记录每轮领取数量，第二批只剩一个名额，达到高水位后暂停。
	run := func(want int) {
		t.Helper()
		if n, err := relay.RunOnce(ctx); err != nil || n != want {
			t.Fatalf("应领取 %d 条，实际 %d，错误 %v", want, n, err)
		}
	}
	if pending, err := c.client.Pending(ctx); err != nil || pending != 0 {
		t.Fatalf("尚未创建的队列应视为空队列 %d %v", pending, err)
	}
	run(3)
	// 队列已经登记。仅拒绝 Inspector 的队列存在性检查，让误放行仍能写入并被断言发现。
	admin := testBucketClient(t, c.cfg.Addr)
	if err := admin.Do(ctx, "ACL", "SETUSER", "default", "-sismember").Err(); err != nil {
		t.Fatal(err)
	}
	n, inspectErr := relay.RunOnce(ctx)
	if err := admin.Do(ctx, "ACL", "SETUSER", "default", "+sismember").Err(); err != nil {
		t.Fatal(err)
	}
	if n != 0 || inspectErr == nil {
		t.Fatalf("Redis 查询失败未暂停领取 %d %v", n, inspectErr)
	}
	check(4)
	run(1)
	run(0)
	check(3)
	if metricValue(t, m.Gatherer(), "hooklane_relay_paused") != 1 || metricValue(t, m.Gatherer(), "hooklane_backpressure_total") != 1 || metricValue(t, m.Gatherer(), "hooklane_outbox_publish_total", "result", "success") != 4 {
		t.Fatal("触发背压后的状态或发布计数错误")
	}
	tasks, err := c.inspector.ListPendingTasks(queue.QueueName)
	if err != nil || len(tasks) != 4 {
		t.Fatalf("高水位队列应有四条任务，实际 %d，错误 %v", len(tasks), err)
	}
	if err := c.inspector.ArchiveTask(queue.QueueName, tasks[0].ID); err != nil {
		t.Fatal(err)
	}
	run(0)
	check(3)
	if metricValue(t, m.Gatherer(), "hooklane_backpressure_total") != 1 {
		t.Fatal("暂停期间不应重复统计背压")
	}
	// 归档不减少队列总大小，但 Pending 恰好降至低水位，后台循环应再次填满两个名额。
	if err := c.inspector.ArchiveTask(queue.QueueName, tasks[1].ID); err != nil {
		t.Fatal(err)
	}
	loopCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	// 运行正式轮询流程，校验低水位恢复无需重新启动 Relay。
	go func() {
		defer close(done)
		relay.Run(loopCtx)
	}()
	// 异常退出时也先排空后台发布，再由夹具释放共享资源。
	defer func() {
		stop()
		<-done
	}()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		info, err := c.inspector.GetQueueInfo(queue.QueueName)
		if err != nil {
			t.Fatal(err)
		}
		if info.Pending == 4 && info.Archived == 2 {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("低水位后未恢复发布")
		}
	}
	stop()
	<-done
	check(1)
	if metricValue(t, m.Gatherer(), "hooklane_outbox_publish_total", "result", "success") != 6 {
		t.Fatal("低水位恢复后的确认计数错误")
	}
	var published int
	if err := c.pool.QueryRow(ctx, "SELECT count(*) FROM outbox_events WHERE status='published' AND publish_attempts=1").Scan(&published); err != nil || published != 6 {
		t.Fatalf("预期六条任务完成发布并各自只领取一次，实际 %d，错误 %v", published, err)
	}
}
