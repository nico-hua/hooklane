//go:build integration

package tests

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/worker/recovery"
	"github.com/redis/go-redis/v9"
)

// newRecovery 创建独立的恢复实例，测试结束时先关闭检查连接，再清理临时容器。
func (c consumerFixture) newRecovery(t *testing.T, size int) *recovery.Recovery {
	t.Helper()
	r, err := recovery.New(c.pool, c.cfg, recovery.Config{
		Interval: time.Second, BatchSize: size, PendingTimeout: time.Minute,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	r.WithMetrics(c.workerMetrics)
	// 每个实例拥有自己的 Redis 连接池。
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	return r
}

// publishForRecovery 通过正式事件入口和 Relay 创建一条已经确认发布的任务。
func (c consumerFixture) publishForRecovery(ctx context.Context, t *testing.T, key string) string {
	t.Helper()
	id := c.createTask(ctx, t, key)
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("应发布一条任务，实际 %d，错误 %v", n, err)
	}
	return id
}

// agePublications 让临时库内的任务同时超过检查阈值，验证时间相同时仍能按 ID 翻页。
func (c consumerFixture) agePublications(ctx context.Context, t *testing.T, want int64) {
	t.Helper()
	tag, err := c.pool.Exec(ctx, `UPDATE outbox_events SET published_at=now()-interval '2 minutes'
		WHERE status='published' AND publish_attempts=1`)
	if err != nil || tag.RowsAffected() != want {
		t.Fatalf("预期 %d 条首次发布记录，实际 %d，错误 %v", want, tag.RowsAffected(), err)
	}
}

// TestRecoveryPending 验证游标能越过正常排队的任务，丢失和归档的任务均由原 Relay 同代补发。
func TestRecoveryPending(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ids := []string{
		c.publishForRecovery(ctx, t, "pending-a"),
		c.publishForRecovery(ctx, t, "pending-b"),
		c.publishForRecovery(ctx, t, "pending-c"),
	}
	slices.Sort(ids)
	if err := c.inspector.DeleteTask(queue.QueueName, ids[1]); err != nil {
		t.Fatal(err)
	}
	if err := c.inspector.ArchiveTask(queue.QueueName, ids[2]); err != nil {
		t.Fatal(err)
	}
	if n, err := c.newRecovery(t, 3).RecoverPending(ctx); err != nil || n != 0 {
		t.Fatalf("未超过阈值时不应恢复，实际 %d，错误 %v", n, err)
	}
	c.agePublications(ctx, t, 3)
	r := c.newRecovery(t, 1)
	for i, want := range []int{0, 1, 1} {
		if n, err := r.RecoverPending(ctx); err != nil || n != want {
			t.Fatalf("第 %d 页应恢复 %d 条，实际 %d，错误 %v", i+1, want, n, err)
		}
	}
	if metricValue(t, c.workerMetrics.Gatherer(), "hooklane_recoveries_total", "type", "pending") != 2 {
		t.Fatal("未按实际重置数量统计待发布任务恢复")
	}
	// 检查完成后首条才丢失。允许完整一页后先读到空页，再从头检查。
	if err := c.inspector.DeleteTask(queue.QueueName, ids[0]); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		n, err := r.RecoverPending(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n == 1 {
			break
		}
	}
	var ready int
	err := c.pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events o JOIN event_deliveries d ON d.id=o.delivery_id
		WHERE o.id::text=ANY($1::text[]) AND o.generation=d.generation AND d.generation=1 AND d.status='pending'
		AND o.status='ready' AND o.publish_attempts=1 AND o.published_at IS NULL AND o.available_at<=now()
		AND o.lock_token IS NULL AND o.locked_until IS NULL`, ids).Scan(&ready)
	if err != nil || ready != 3 {
		t.Fatalf("应保留三条原代次任务及发布次数并释放租约，实际 %d，错误 %v", ready, err)
	}
	info, err := c.inspector.GetQueueInfo(queue.QueueName)
	if err != nil || info.Pending != 0 || info.Archived != 1 {
		t.Fatalf("Recovery 不得直接重新入队或唤醒归档，队列 %v，错误 %v", info, err)
	}
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 3 {
		t.Fatalf("应由 Relay 补发三条任务，实际 %d，错误 %v", n, err)
	}
	c.verifyRelayTasks(ctx, t, c.inspector, 3)
	_, probe, resume := c.startConsumer(t, c.pool, 10*time.Second)
	resume()
	for range ids {
		if lease := probe.next(ctx, t); lease.Generation != 1 || !lease.LockToken.Valid {
			t.Fatal("恢复后消费者应取得首代投递的执行权")
		}
	}
	for _, id := range ids {
		c.waitConsumerTask(ctx, t, id, asynq.TaskStateCompleted)
	}
}

// TestRecoveryQueueLoss 区分无法访问 Redis 与队列确实丢失，并验证长驻发布客户端能够重建队列。
func TestRecoveryQueueLoss(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	id := c.publishForRecovery(ctx, t, "queue-loss")
	c.agePublications(ctx, t, 1)
	offline := c
	offline.cfg.Addr = "127.0.0.1:1"
	if n, err := offline.newRecovery(t, 1).RecoverPending(ctx); n != 0 || ctx.Err() != nil {
		t.Fatalf("连接异常时应限时跳过，恢复数 %d，错误 %v", n, err)
	}
	c.checkInspectionTimeout(ctx, t)
	if err := c.inspector.DeleteQueue(queue.QueueName, true); err != nil {
		t.Fatal(err)
	}
	if n, err := c.newRecovery(t, 1).RecoverPending(ctx); err != nil || n != 1 {
		t.Fatalf("确认队列丢失后应恢复原发布记录，实际 %d，错误 %v", n, err)
	}
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("原 Relay 应重新发布任务，实际 %d，错误 %v", n, err)
	}
	if task := c.verifyRelayTasks(ctx, t, c.inspector, 1); task.OutboxID != id {
		t.Fatal("重新创建队列后任务 ID 发生变化")
	}
}

// checkInspectionTimeout 暂停测试容器的 Redis 响应，核实超时会记录错误且不重置发布状态。
func (c consumerFixture) checkInspectionTimeout(ctx context.Context, t *testing.T) {
	t.Helper()
	// 固定管理连接，避免在暂停期间新建连接时阻塞于握手。清理预算覆盖 Redis 的自动解除期限。
	admin := redis.NewClient(&redis.Options{Addr: c.cfg.Addr, ReadTimeout: 12 * time.Second, MaxRetries: -1})
	control := admin.Conn()
	// 只暂停独立测试实例，解除暂停后归还连接并释放连接池。
	defer func() {
		if err := control.ClientUnpause(ctx).Err(); err != nil {
			t.Error(err)
		}
		if err := control.Close(); err != nil {
			t.Error(err)
		}
		if err := admin.Close(); err != nil {
			t.Error(err)
		}
	}()
	var logs bytes.Buffer
	r, err := recovery.New(c.pool, c.cfg, recovery.Config{
		Interval: time.Second, BatchSize: 1, PendingTimeout: time.Minute,
	}, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	// 检查连接独立于管理连接，退出时由测试回收。
	defer func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := control.ClientPause(ctx, 10*time.Second).Err(); err != nil {
		t.Fatal(err)
	}
	limit, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if n, err := r.RecoverPending(limit); n != 0 || limit.Err() != nil ||
		!bytes.Contains(logs.Bytes(), []byte("inspection_failed")) {
		t.Fatalf("Redis 超时应记录核查失败且保留任务，恢复数 %d，错误 %v", n, err)
	}
}

// TestRecoveryPendingStates 在独立 Asynq 中保留执行中、等待重试、定时及内容不符的归档任务。
func TestRecoveryPendingStates(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	retry := c.publishForRecovery(ctx, t, "retry")
	active := c.publishForRecovery(ctx, t, "active")
	scheduled := c.publishForRecovery(ctx, t, "scheduled")
	conflict := c.publishForRecovery(ctx, t, "conflict")
	c.agePublications(ctx, t, 4)
	opt := asynq.RedisClientOpt{Addr: c.cfg.Addr}
	client := asynq.NewClient(opt)
	// 独立客户端只用于构造定时任务，不接触开发队列。
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	info, err := c.inspector.GetTaskInfo(queue.QueueName, scheduled)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{scheduled, conflict} {
		if err := c.inspector.DeleteTask(queue.QueueName, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := client.EnqueueContext(ctx, asynq.NewTask(queue.TaskType, info.Payload),
		asynq.Queue(queue.QueueName), asynq.TaskID(scheduled), asynq.ProcessIn(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// 任务 ID 和类型均正确，只有关联投递与数据库不符。
	other, err := queue.DecodeTask(info.Payload)
	if err != nil {
		t.Fatal(err)
	}
	other.OutboxID = conflict
	if err := c.client.Enqueue(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := c.inspector.ArchiveTask(queue.QueueName, conflict); err != nil {
		t.Fatal(err)
	}
	server := asynq.NewServer(opt, asynq.Config{
		Concurrency: 1, Queues: map[string]int{queue.QueueName: 1}, LogLevel: asynq.ErrorLevel,
		// 重试时间应晚于本测试截止时间，以免重试任务自行转为排队状态。
		RetryDelayFunc: func(int, error, *asynq.Task) time.Duration { return time.Hour },
	})
	// 第一条任务在领取前失败，第二条停在领取前，确保两条投递在库中都保持 pending。
	err = server.Start(asynq.HandlerFunc(func(taskCtx context.Context, _ *asynq.Task) error {
		if id, _ := asynq.GetTaskID(taskCtx); id == active {
			select {
			case <-ctx.Done():
			case <-taskCtx.Done():
			}
		}
		return errors.New("模拟领取前故障")
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Shutdown)
	c.waitConsumerTask(ctx, t, retry, asynq.TaskStateRetry)
	c.waitConsumerTask(ctx, t, active, asynq.TaskStateActive)
	c.waitConsumerTask(ctx, t, scheduled, asynq.TaskStateScheduled)
	c.waitConsumerTask(ctx, t, conflict, asynq.TaskStateArchived)
	if n, err := c.newRecovery(t, 4).RecoverPending(ctx); err != nil || n != 0 {
		t.Fatalf("队列仍持有任务或归档内容不符时不得恢复，实际 %d，错误 %v", n, err)
	}
	var published int
	err = c.pool.QueryRow(ctx, "SELECT count(*) FROM outbox_events WHERE status='published' AND publish_attempts=1").Scan(&published)
	if err != nil || published != 4 {
		t.Fatalf("四条记录都应保留发布状态，实际 %d，错误 %v", published, err)
	}
}
