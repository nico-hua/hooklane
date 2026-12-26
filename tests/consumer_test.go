//go:build integration

package tests

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/outbox/repo"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/worker/consumer"
	"github.com/nico-hua/hooklane/internal/worker/producer"
)

// consumerProbe 在执行边界暂停任务，让测试从另一个连接观察已提交的租约，不发送 HTTP 请求。
type consumerProbe struct {
	started  chan eventdeliveries.Lease
	resume   chan struct{}
	finished atomic.Int32
	canceled atomic.Int32
}

// Execute 只在隔离测试中接收执行权，记录正常排空的次数，不改写投递状态。
func (p *consumerProbe) Execute(ctx context.Context, lease eventdeliveries.Lease) error {
	select {
	case p.started <- lease:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-p.resume:
		p.finished.Add(1)
		return nil
	case <-ctx.Done():
		p.canceled.Add(1)
		return ctx.Err()
	}
}

// next 等待执行器收到任务，限时防止消费或路由故障导致测试挂起。
func (p *consumerProbe) next(ctx context.Context, t *testing.T) eventdeliveries.Lease {
	t.Helper()
	select {
	case lease := <-p.started:
		return lease
	case <-ctx.Done():
		t.Fatal("未等到已提交的投递租约")
		return eventdeliveries.Lease{}
	}
}

type consumerFixture struct {
	orgFixture
	cfg           queue.Config
	client        *producer.Client
	inspector     *asynq.Inspector
	relay         *producer.Relay
	owner         orgAccount
	base          string
	signingKey    []byte
	workerMetrics *metrics.Worker
}

// checkWorkerMetric 读取进程注册表，核对真实任务产生的计数、活跃量或直方图样本数。
func (c consumerFixture) checkWorkerMetric(t *testing.T, name string, want float64, labels ...string) {
	t.Helper()
	got := metricValue(t, c.workerMetrics.Gatherer(), "hooklane_"+name, labels...)
	if got != want {
		t.Errorf("指标 %s%v 期望 %v，实际 %v", name, labels, want, got)
	}
}

// newConsumerFixture 为消费和恢复测试创建隔离的数据库、队列和订阅，每次提交只生成一条投递。
func newConsumerFixture(t *testing.T) consumerFixture {
	t.Helper()
	f := newOrgFixture(t)
	admin := newRelayRedis(t)
	cfg := queue.Config{Addr: admin.Options().Addr}
	client := producer.NewClient(cfg, 3*time.Second)
	// 所有子测试的消费者先退出，再释放共用的发布客户端和容器。
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	relay, err := producer.NewRelay(f.pool, client, producer.Config{
		BatchSize: 3, PublishConcurrency: 3, PollInterval: time.Second,
		QueueHighWatermark: 200, QueueLowWatermark: 100,
		LeaseDuration: 30 * time.Second, PublishTimeout: 3 * time.Second,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	owner, org, project := f.endpointProject(t.Context(), t, "consumer@example.com")
	base := projectBase(org, project)
	response := f.call(t.Context(), "POST", base+"/endpoints", owner.token, newEndpoint)
	id := createdID(t, response)
	key := readSigningKey(t, response)
	createdID(t, f.call(t.Context(), "POST", base+"/endpoints/"+id+"/subscription", owner.token, allEvents))
	return consumerFixture{f, cfg, client, asynq.NewInspectorFromRedisClient(admin), relay, owner, base, key, metrics.NewWorker()}
}

// TestConsumer 仅使用临时 PostgreSQL 和 Redis，依次验证真实的发布、消费、重试和排空流程。
func TestConsumer(t *testing.T) {
	c := newConsumerFixture(t)
	t.Run("beforeConfirmation", c.beforeConfirmation)
	t.Run("concurrentRelay", c.concurrentRelay)
	t.Run("futureGeneration", c.futureGeneration)
	// Relay 在队列重试期间恢复，原任务应保留消费机会。
	t.Run("uncertainPublish", func(t *testing.T) { c.uncertainPublish(t, false) })
	// Relay 直到队列重试耗尽后才恢复，已归档的同一任务需重新唤醒。
	t.Run("archivedPublish", func(t *testing.T) { c.uncertainPublish(t, true) })
	t.Run("databaseRetryLimit", c.databaseRetryLimit)
	t.Run("executorTimeout", c.executorTimeout)
	t.Run("concurrencyAndDrain", c.concurrencyAndDrain)
}

// startConsumer 通过正式 ServeMux 装配测试执行器，失败退出时先放行执行器再关闭消费者。
func (c consumerFixture) startConsumer(t *testing.T, pool *pgxpool.Pool, timeout time.Duration) (*consumer.Server, *consumerProbe, func()) {
	t.Helper()
	probe := &consumerProbe{started: make(chan eventdeliveries.Lease, 3), resume: make(chan struct{})}
	handler, err := consumer.NewHandler(eventdeliveries.NewService(pool), probe, 30*time.Second, timeout, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	server, err := consumer.NewServer(c.cfg, 2, timeout, handler.WithMetrics(c.workerMetrics))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Shutdown)
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	// 正常断言和测试清理均可放行，通道只关闭一次。
	resume := sync.OnceFunc(func() { close(probe.resume) })
	t.Cleanup(resume)
	return server, probe, resume
}

// createTask 通过生产路由创建一条有且仅有一个订阅匹配的投递。
func (c consumerFixture) createTask(ctx context.Context, t *testing.T, key string) string {
	t.Helper()
	event := eventResponse(t, c.withIdempotencyKey(key).call(ctx, "POST", c.base+"/events", c.owner.token, paidEvent), 202)
	ids := c.initialOutbox(ctx, t, event)
	if len(ids) != 1 {
		t.Fatalf("预期一条待发布任务，实际 %d", len(ids))
	}
	return ids[0]
}

// enqueueLeased 拆开 Relay 的领取、入队和确认步骤，让消费者遇到可控的数据库状态。
func (c consumerFixture) enqueueLeased(ctx context.Context, t *testing.T, key string) (repo.ClaimOutboxEventsRow, queue.Task) {
	t.Helper()
	id := c.createTask(ctx, t, key)
	rows, err := repo.New(c.pool).ClaimOutboxEvents(ctx, repo.ClaimOutboxEventsParams{
		BatchSize: 1, LeaseDuration: pgtype.Interval{Microseconds: time.Minute.Microseconds(), Valid: true},
	})
	if err != nil || len(rows) != 1 || rows[0].ID.String() != id {
		t.Fatalf("未能领取新建的任务，错误 %v", err)
	}
	row := rows[0]
	task := queue.Task{OutboxID: id, DeliveryID: row.DeliveryID.String(), Generation: row.Generation}
	if err := c.client.Enqueue(ctx, task); err != nil {
		t.Fatal(err)
	}
	return row, task
}

// waitConsumerTask 轮询 Redis 的实际状态。未设置保留期，成功确认后 Asynq 会移除任务。
func (c consumerFixture) waitConsumerTask(ctx context.Context, t *testing.T, id string, want asynq.TaskState) *asynq.TaskInfo {
	t.Helper()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		info, err := c.inspector.GetTaskInfo(queue.QueueName, id)
		if want == asynq.TaskStateCompleted && errors.Is(err, asynq.ErrTaskNotFound) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		if info.State == want {
			return info
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("等待任务进入 %s 超时，当前 %s，已重试 %d 次", want, info.State, info.Retried)
		}
	}
}

// beforeConfirmation 验证消费可早于发布确认，且 Asynq 释放任务 ID 后重复入队不会再次执行。
func (c consumerFixture) beforeConfirmation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	row, task := c.enqueueLeased(ctx, t, "consumer-leased")
	_, probe, resume := c.startConsumer(t, c.pool, 15*time.Second)
	lease := probe.next(ctx, t)
	c.checkWorkerMetric(t, "worker_active", 1)
	if lease.Delivery.ID != task.DeliveryID || lease.Delivery.TargetURL != endpointURL ||
		lease.Generation != 1 || !lease.LockToken.Valid || lease.LockToken == row.LockToken {
		t.Fatal("执行器收到的投递快照、代次或执行令牌不正确")
	}
	var committed bool
	err := c.pool.QueryRow(ctx, `SELECT status='processing' AND lock_token=$2 AND locked_until=$3 AND locked_until>now()
		FROM event_deliveries WHERE id=$1`, row.DeliveryID, lease.LockToken, lease.LockedUntil).Scan(&committed)
	if err != nil || !committed {
		t.Fatalf("执行器启动前应已提交独立的执行租约，错误 %v", err)
	}
	n, err := repo.New(c.pool).MarkOutboxPublished(ctx, repo.MarkOutboxPublishedParams{ID: row.ID, LockToken: row.LockToken})
	if err != nil || n != 1 {
		t.Fatalf("消费不能清除发布令牌，确认更新 %d 行，错误 %v", n, err)
	}
	resume()
	c.waitConsumerTask(ctx, t, task.OutboxID, asynq.TaskStateCompleted)
	if err := c.client.Enqueue(ctx, task); err != nil {
		t.Fatal(err)
	}
	c.waitConsumerTask(ctx, t, task.OutboxID, asynq.TaskStateCompleted)
	if probe.finished.Load() != 1 {
		t.Fatal("重复消费不应再次调用执行器")
	}
	c.checkWorkerMetric(t, "worker_active", 0)
}

// concurrentRelay 让两个后台组件同时运行，确认停止发布不会取消已经交给消费者的执行权。
func (c consumerFixture) concurrentRelay(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	id := c.createTask(ctx, t, "consumer-live-relay")
	_, probe, resume := c.startConsumer(t, c.pool, 10*time.Second)
	relayCtx, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer stop()
	// 仅启动真实的发布循环，消费并发由 Asynq Server 自行管理。
	wg.Go(func() { c.relay.Run(relayCtx) })
	lease := probe.next(ctx, t)
	stop()
	wg.Wait()
	var ok bool
	err := c.pool.QueryRow(ctx, `SELECT o.status='published' AND d.status='processing'
		AND d.lock_token=$2 AND o.lock_token IS NULL FROM outbox_events o
		JOIN event_deliveries d ON d.id=o.delivery_id WHERE o.id=$1`, id, lease.LockToken).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("发布排空后应保留消费者独立的执行令牌，错误 %v", err)
	}
	resume()
	c.waitConsumerTask(ctx, t, id, asynq.TaskStateCompleted)
	if probe.finished.Load() != 1 {
		t.Fatal("Relay 停止后执行器应正常完成一次交接")
	}
}

// futureGeneration 验证带有真实标识的超前消息会被立即归档，不修改尚未发布的投递。
func (c consumerFixture) futureGeneration(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	id := c.createTask(ctx, t, "consumer-future")
	var deliveryID string
	err := c.pool.QueryRow(ctx, "SELECT delivery_id::text FROM outbox_events WHERE id=$1", id).Scan(&deliveryID)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.client.Enqueue(ctx, queue.Task{OutboxID: id, DeliveryID: deliveryID, Generation: 2}); err != nil {
		t.Fatal(err)
	}
	_, probe, _ := c.startConsumer(t, c.pool, 5*time.Second)
	info := c.waitConsumerTask(ctx, t, id, asynq.TaskStateArchived)
	if info.Retried != 0 || len(probe.started) != 0 {
		t.Fatal("超前代次不允许重试或交给执行器")
	}
	// 关闭测试用的异常调度，使后续场景的 Relay 不会尝试发布这条冲突任务。
	tag, err := c.pool.Exec(ctx, `UPDATE outbox_events o SET status='closed' FROM event_deliveries d
		WHERE o.id=$1 AND o.status='ready' AND d.id=o.delivery_id AND d.status='pending'
		AND d.generation=1 AND d.lock_token IS NULL`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("非法代次改变了任务或投递，错误 %v", err)
	}
}

// uncertainPublish 模拟 Redis 已经收下任务而发布者收到错误，将 Outbox 退回 ready 后应保留执行机会。
func (c consumerFixture) uncertainPublish(t *testing.T, archived bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	row, task := c.enqueueLeased(ctx, t, fmt.Sprintf("consumer-uncertain-%t", archived))
	n, err := repo.New(c.pool).ReleaseOutboxEvent(ctx, repo.ReleaseOutboxEventParams{
		ID: row.ID, LockToken: row.LockToken, RetryDelay: pgtype.Interval{Valid: true},
		LastError: pgtype.Text{String: "enqueue_timeout", Valid: true},
	})
	if err != nil || n != 1 {
		t.Fatalf("未能将发布任务退回 ready，错误 %v", err)
	}
	_, probe, resume := c.startConsumer(t, c.pool, 15*time.Second)
	if archived {
		info := c.waitConsumerTask(ctx, t, task.OutboxID, asynq.TaskStateArchived)
		if info.Retried != 3 {
			t.Fatalf("Outbox 尚未重新发布时应耗尽重试才归档，实际重试 %d 次", info.Retried)
		}
	} else {
		c.waitConsumerTask(ctx, t, task.OutboxID, asynq.TaskStateRetry)
	}
	var status string
	err = c.pool.QueryRow(ctx, "SELECT status FROM event_deliveries WHERE id=$1", row.DeliveryID).Scan(&status)
	if err != nil || status != "pending" || len(probe.started) != 0 {
		t.Fatalf("ready 阶段应当等待重新发布，状态 %q，错误 %v", status, err)
	}
	if count, err := c.relay.RunOnce(ctx); err != nil || count != 1 {
		t.Fatalf("应能重新发布同一条任务，领取 %d 条，错误 %v", count, err)
	}
	if lease := probe.next(ctx, t); lease.Delivery.ID != task.DeliveryID {
		t.Fatal("重试领取了其他投递")
	}
	resume()
	c.waitConsumerTask(ctx, t, task.OutboxID, asynq.TaskStateCompleted)
}

// databaseRetryLimit 使用同一临时 PostgreSQL 的不存在库名制造连接失败，验证基础设施重试有上限。
func (c consumerFixture) databaseRetryLimit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	id := c.createTask(ctx, t, "consumer-unavailable")
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("预期发布一条任务，实际 %d，错误 %v", n, err)
	}
	cfg := c.pool.Config()
	cfg.ConnConfig.Database = "hooklane_unavailable"
	unavailable, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unavailable.Close)
	_, probe, _ := c.startConsumer(t, unavailable, 15*time.Second)
	info := c.waitConsumerTask(ctx, t, id, asynq.TaskStateArchived)
	if info.MaxRetry != 3 || info.Retried != 3 || len(probe.started) != 0 {
		t.Fatalf("连接故障应在重试三次后归档，实际 %d/%d", info.Retried, info.MaxRetry)
	}
	var pending bool
	err = c.pool.QueryRow(ctx, `SELECT d.status='pending' AND d.lock_token IS NULL AND d.locked_until IS NULL
		FROM event_deliveries d JOIN outbox_events o ON o.delivery_id=d.id WHERE o.id=$1`, id).Scan(&pending)
	if err != nil || !pending {
		t.Fatalf("数据库连接失败不应伪造业务执行结果，错误 %v", err)
	}
}

// executorTimeout 不主动放行执行器，验证停机等待超时取消，已领取的投递留给恢复流程。
func (c consumerFixture) executorTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	id := c.createTask(ctx, t, "consumer-timeout")
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("预期发布一条任务，实际 %d，错误 %v", n, err)
	}
	server, probe, _ := c.startConsumer(t, c.pool, time.Second)
	lease := probe.next(ctx, t)
	server.Stop()
	server.Shutdown()
	info, err := c.inspector.GetTaskInfo(queue.QueueName, id)
	if err != nil || info.State != asynq.TaskStateArchived || info.Retried != 0 ||
		probe.canceled.Load() != 1 || probe.finished.Load() != 0 {
		t.Fatalf("执行超时应取消执行器并直接归档，错误 %v", err)
	}
	var retained bool
	err = c.pool.QueryRow(ctx, `SELECT status='processing' AND lock_token=$2 AND locked_until=$3
		FROM event_deliveries WHERE id=$1`, lease.Delivery.ID, lease.LockToken, lease.LockedUntil).Scan(&retained)
	if err != nil || !retained {
		t.Fatalf("执行中断后应保留 processing 及原租约，错误 %v", err)
	}
}

// concurrencyAndDrain 验证三个已发布任务中只有两个并发执行，停机时排空这两个并保留第三个。
func (c consumerFixture) concurrencyAndDrain(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	for i := range 3 {
		c.createTask(ctx, t, fmt.Sprintf("consumer-drain-%d", i))
	}
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 3 {
		t.Fatalf("预期发布三条任务，实际 %d，错误 %v", n, err)
	}
	server, probe, resume := c.startConsumer(t, c.pool, 15*time.Second)
	first, second := probe.next(ctx, t), probe.next(ctx, t)
	server.Stop()
	info, err := c.inspector.GetQueueInfo(queue.QueueName)
	if err != nil || info.Active != 2 || info.Pending != 1 || first.Delivery.ID == second.Delivery.ID {
		t.Fatalf("停止领取时应有两个不同任务在途、一个仍在等待，队列 %v，错误 %v", info, err)
	}
	drained := make(chan int32, 1)
	// 停机方在返回时采集已排空的数量，避免稍后才完成的执行器掩盖提前退出。
	go func() {
		server.Shutdown()
		drained <- probe.finished.Load()
	}()
	resume()
	select {
	case n := <-drained:
		if n != 2 {
			t.Fatalf("停机应等待两个执行器正常完成，实际 %d", n)
		}
	case <-ctx.Done():
		t.Fatal("消费者停机超时")
	}
	info, err = c.inspector.GetQueueInfo(queue.QueueName)
	if err != nil || info.Active != 0 || info.Pending != 1 {
		t.Fatalf("排空时不应领取第三个任务，队列 %v，错误 %v", info, err)
	}
}
