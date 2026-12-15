//go:build integration

package tests

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/delivery_attempts"
	"github.com/nico-hua/hooklane/internal/dispatcher"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/outbox/repo"
	"github.com/nico-hua/hooklane/internal/worker/retry"
)

// newRetryScheduler 为重启和竞争测试装配各自独立的调度器，共享临时数据库。
func (c consumerFixture) newRetryScheduler(t *testing.T, policy eventdeliveries.RetryPolicy, batch int) *retry.Scheduler {
	t.Helper()
	logger := slog.New(slog.DiscardHandler)
	service, err := eventdeliveries.NewServiceWithRetry(c.pool, policy, logger)
	if err != nil {
		t.Fatal(err)
	}
	s, err := retry.New(service, retry.Config{BatchSize: batch, Interval: 20 * time.Millisecond}, logger)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// awaitRetryOutbox 重新启动扫描循环，等待数据库产生对应代次的任务后取消并确认调度器退出。
func (c consumerFixture) awaitRetryOutbox(ctx context.Context, t *testing.T, policy eventdeliveries.RetryPolicy, id string, generation int) string {
	t.Helper()
	s := c.newRetryScheduler(t, policy, 1)
	running, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	// 调度器只通过数据库读取上次进程提交的计划，不传入任何内存任务。
	go func() { defer close(done); s.Run(running) }()
	// 即使检查失败也必须在关闭测试数据库之前停止扫描。
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Error("重试调度未能及时退出")
		}
	}()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		var task string
		err := c.pool.QueryRow(ctx, `SELECT COALESCE((SELECT o.id::text FROM outbox_events o
            JOIN event_deliveries d ON d.id=o.delivery_id AND d.generation=o.generation
            WHERE d.id=$1 AND d.generation=$2 AND d.status='pending' AND d.next_retry_at IS NULL
              AND o.status='ready' AND d.xmin=o.xmin AND o.publish_attempts=0),'')`, id, generation).Scan(&task)
		if err != nil {
			t.Fatal(err)
		}
		if task != "" {
			return task
		}
		select {
		case <-ctx.Done():
			t.Fatal("未等到已换代的投递和新 Outbox")
		case <-ticker.C:
		}
	}
}

// TestRetryWebhook 经真实 Relay、Redis 和消费者完成两次 503 后的成功投递，每次启动均使用空的进程内状态。
func TestRetryWebhook(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	const target = "http://93.184.216.34/original"
	const body = `{"event_type":"order.paid","data":{"order_id":9007199254740993,"amount":199}}`
	c.webhookTarget(ctx, t, target)
	event := eventResponse(t, c.withIdempotencyKey("retry-webhook").call(ctx, "POST", c.base+"/events", c.owner.token, body), 202)
	task := c.initialOutbox(ctx, t, event)[0]
	var id, secret string
	if err := c.pool.QueryRow(ctx, "SELECT id::text,signing_secret_id::text FROM event_deliveries WHERE event_id=$1", event.ID).Scan(&id, &secret); err != nil {
		t.Fatal(err)
	}
	c.webhookTarget(ctx, t, "http://93.184.216.34/changed")
	var calls atomic.Int32
	var lastTimestamp atomic.Int64
	// 每次按接收方实际读到的原始请求体验签，真实连接仅允许指向本地 httptest。
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		number := calls.Add(1)
		c.checkWebhookRequest(t, r, int(number))
		stamp, err := strconv.ParseInt(r.Header.Get("X-Hooklane-Timestamp"), 10, 64)
		if err != nil || stamp <= lastTimestamp.Swap(stamp) || r.Header.Get("X-Hooklane-Delivery-Id") != id ||
			r.Header.Get("X-Hooklane-Event-Id") != event.ID || r.URL.Path != "/original" {
			t.Error("重试未使用稳定的事件、投递和地址快照，或未重新生成时间戳")
		}
		if number < 3 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
	}))
	defer receiver.Close()
	// 秒级时间戳需跨秒才能观察到变化，使用至少一秒的真实延迟，无需固定休眠。
	policy := eventdeliveries.RetryPolicy{Enabled: true, MaxRetries: 2, BaseDelay: 2 * time.Second, MaxDelay: 2 * time.Second}
	for generation := 1; generation <= 3; generation++ {
		if generation > 1 {
			task = c.awaitRetryOutbox(ctx, t, policy, id, generation)
		}
		if n, err := c.relay.RunOnce(ctx); err != nil || n != 1 {
			t.Fatalf("期望发布一条任务，得到 %d，错误 %v", n, err)
		}
		// 每代结束即排空并关闭真实消费者，确保下次启动只根据持久化状态继续。
		if !t.Run(fmt.Sprintf("generation%d", generation), func(t *testing.T) {
			c.startConsumerWithPolicy(t, dispatcher.NewForTest(3*time.Second, 64, receiver.Listener.Addr().String()), policy)
			c.waitConsumerTask(ctx, t, task, asynq.TaskStateCompleted)
		}) {
			return
		}
		var ok bool
		err := c.pool.QueryRow(ctx, `SELECT d.generation=$2 AND d.retry_count=least($2::int,2)
            AND d.event_id=$3 AND d.signing_secret_id=$4 AND d.target_url=$5
            AND d.status=CASE WHEN $2=3 THEN 'succeeded' ELSE 'retry_scheduled' END
            AND (d.next_retry_at IS NULL)=($2=3) AND d.lock_token IS NULL AND d.locked_until IS NULL
            AND (SELECT count(*)=$2 AND bool_and(status='closed' AND publish_attempts=1) FROM outbox_events WHERE delivery_id=d.id)
            AND (SELECT count(*)=$2 AND bool_and(attempt_number=generation
                AND status=CASE WHEN generation=3 THEN 'succeeded' ELSE 'failed' END
                AND http_status_code=CASE WHEN generation=3 THEN 200 ELSE 503 END)
                FROM delivery_attempts WHERE delivery_id=d.id)
            FROM event_deliveries d WHERE d.id=$1`, id, generation, event.ID, secret, target).Scan(&ok)
		if err != nil || !ok || int(calls.Load()) != generation {
			t.Fatalf("第 %d 代重试记录或发送次数错误，错误 %v", generation, err)
		}
	}
}

// failForRetry 使用真实的领取和尝试事务记录一次 503，留存旧租约以验证迟到写入。
func (c consumerFixture) failForRetry(ctx context.Context, t *testing.T, key string) (eventdeliveries.Lease, pgtype.UUID) {
	t.Helper()
	row, _ := c.enqueueLeased(ctx, t, key)
	lease := c.claimAttemptLease(ctx, t, row.ID, row.DeliveryID, 1)
	service := eventdeliveries.NewService(c.pool)
	item, started, err := service.StartExecution(ctx, lease)
	if err != nil || !started {
		t.Fatalf("创建首次尝试失败 %v", err)
	}
	if _, err := service.FinishExecution(ctx, lease, item.AttemptID, deliveryattempts.Result{
		Status: "failed", HTTPStatusCode: 503, ErrorMessage: "http_status",
	}); err != nil {
		t.Fatal(err)
	}
	assertStaleLease(ctx, t, repo.New(c.pool), row)
	return lease, item.AttemptID
}

// TestRetryResultRollback 在结果事务最后一步拒绝关闭 Outbox，验证尝试、预算和排期全部回滚。
func TestRetryResultRollback(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	row, _ := c.enqueueLeased(ctx, t, "retry-rollback")
	lease := c.claimAttemptLease(ctx, t, row.ID, row.DeliveryID, 1)
	service := eventdeliveries.NewService(c.pool)
	item, started, err := service.StartExecution(ctx, lease)
	if err != nil || !started {
		t.Fatalf("未获得投递尝试 %v", err)
	}
	if _, err := c.pool.Exec(ctx, "ALTER TABLE outbox_events ADD CONSTRAINT reject_close CHECK (status <> 'closed')"); err != nil {
		t.Fatal(err)
	}
	failure := deliveryattempts.Result{Status: "unknown", ErrorMessage: "connection_lost"}
	if _, err := service.FinishExecution(ctx, lease, item.AttemptID, failure); err == nil {
		t.Fatal("关闭旧调度失败必须向消费者报告内部错误")
	}
	c.assertOpenAttempt(ctx, t, lease, "leased")
	var untouched bool
	err = c.pool.QueryRow(ctx, "SELECT retry_count=0 AND next_retry_at IS NULL FROM event_deliveries WHERE id=$1", row.DeliveryID).Scan(&untouched)
	if err != nil || !untouched {
		t.Fatalf("失败事务留下了重试预算或排期变化 %v", err)
	}
}

// TestRetryScheduling 验证提前扫描、整批回滚、跳锁、多实例竞争、停用新重试后接管旧计划和旧执行权隔离。
func TestRetryScheduling(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	old, attempt := c.failForRetry(ctx, t, "retry-1")
	c.failForRetry(ctx, t, "retry-2")
	c.failForRetry(ctx, t, "retry-3")
	policy := eventdeliveries.DefaultRetryPolicy()
	policy.Enabled = false
	s := c.newRetryScheduler(t, policy, 3)
	if _, err := c.pool.Exec(ctx, "UPDATE event_deliveries SET next_retry_at=now()+interval '1 hour' WHERE status='retry_scheduled'"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RunOnce(ctx); err != nil || n != 0 {
		t.Fatalf("未到期的计划被提前处理 %d，错误 %v", n, err)
	}
	if _, err := c.pool.Exec(ctx, `UPDATE event_deliveries SET next_retry_at=clock_timestamp()-interval '1 second';
        ALTER TABLE outbox_events ADD CONSTRAINT only_initial CHECK (generation=1)`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RunOnce(ctx); err == nil || n != 0 {
		t.Fatalf("写入新调度失败没有回滚 %d，错误 %v", n, err)
	}
	var ok bool
	err := c.pool.QueryRow(ctx, `SELECT count(*)=3 AND bool_and(d.status='retry_scheduled' AND d.next_retry_at<=now()
        AND d.generation=1 AND d.retry_count=1 AND o.status='closed' AND o.generation=1)
        FROM event_deliveries d JOIN outbox_events o ON o.delivery_id=d.id`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("投递和旧调度必须整体保留 %v", err)
	}
	if _, err := c.pool.Exec(ctx, "ALTER TABLE outbox_events DROP CONSTRAINT only_initial"); err != nil {
		t.Fatal(err)
	}
	blocker, err := c.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	if _, err := blocker.Exec(ctx, "SELECT id FROM event_deliveries WHERE id=$1 FOR UPDATE", old.Delivery.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RunOnce(ctx); err != nil || n != 2 {
		t.Fatalf("须跳过持锁行并完成另两条，实际 %d，错误 %v", n, err)
	}
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	var total atomic.Int32
	for range 4 {
		scheduler := c.newRetryScheduler(t, policy, 1)
		// 统一放行独立调度器，竞争同一已到期投递。
		wg.Go(func() {
			<-start
			n, err := scheduler.RunOnce(ctx)
			if err != nil {
				t.Error(err)
			}
			total.Add(int32(n))
		})
	}
	close(start)
	wg.Wait()
	if total.Load() != 1 {
		t.Fatalf("同一到期任务被调度 %d 次", total.Load())
	}
	service := eventdeliveries.NewService(c.pool)
	if saved, err := service.FinishExecution(ctx, old, attempt, deliveryattempts.Result{Status: "succeeded", HTTPStatusCode: 200}); err != nil || saved {
		t.Fatal(err)
	}
	err = c.pool.QueryRow(ctx, `SELECT count(*)=3 AND bool_and(d.status='pending' AND d.next_retry_at IS NULL
        AND d.generation=2 AND d.retry_count=1 AND o.status='ready' AND o.xmin=d.xmin
        AND a.status='failed' AND (SELECT count(*) FROM outbox_events WHERE delivery_id=d.id)=2)
        FROM event_deliveries d JOIN outbox_events o ON o.delivery_id=d.id AND o.generation=2
        JOIN delivery_attempts a ON a.delivery_id=d.id AND a.generation=1`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("换代未保留计数、首代尝试或新调度 %v", err)
	}
}

// TestRetryBudgetAndRecovery 连续失败耗尽默认预算。在第一次重试开始前模拟崩溃，验证恢复换代不消耗次数。
func TestRetryBudgetAndRecovery(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	first, _ := c.failForRetry(ctx, t, "exhaust-retries")
	id := first.Delivery.ID
	service := eventdeliveries.NewService(c.pool)
	scheduler := c.newRetryScheduler(t, eventdeliveries.DefaultRetryPolicy(), 1)
	for retryNumber := 1; retryNumber <= 5; retryNumber++ {
		// 只提前数据库到期时间，保留调度器的真实行锁、换代和发布流程。
		tag, err := c.pool.Exec(ctx, `UPDATE event_deliveries SET next_retry_at=statement_timestamp()
			WHERE id=$1 AND status='retry_scheduled' AND retry_count=$2 AND next_retry_at IS NOT NULL`, id, retryNumber)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("第 %d 次重试未按预期排期 %v", retryNumber, err)
		}
		if n, err := scheduler.RunOnce(ctx); err != nil || n != 1 {
			t.Fatalf("调度失败 %d %v", n, err)
		}
		if n, err := c.relay.RunOnce(ctx); err != nil || n != 1 {
			t.Fatalf("发布失败 %d %v", n, err)
		}
		var outboxID, deliveryID pgtype.UUID
		var generation int32
		err = c.pool.QueryRow(ctx, `SELECT o.id,d.id,d.generation FROM event_deliveries d
			JOIN outbox_events o ON o.delivery_id=d.id AND o.generation=d.generation
			WHERE d.id=$1 AND d.status='pending' AND d.retry_count=$2 AND o.status='published'`, id, retryNumber).Scan(&outboxID, &deliveryID, &generation)
		if err != nil {
			t.Fatal(err)
		}
		lease := c.claimAttemptLease(ctx, t, outboxID, deliveryID, generation)
		if retryNumber == 1 {
			c.expireAttemptLease(ctx, t, lease)
			lease = c.recoverAttemptLease(ctx, t, lease)
		}
		item, started, err := service.StartExecution(ctx, lease)
		if err != nil || !started {
			t.Fatalf("创建尝试失败 %v", err)
		}
		var ok bool
		err = c.pool.QueryRow(ctx, `SELECT d.generation=$2+2 AND d.retry_count=$2 AND a.attempt_number=$2+1
			FROM event_deliveries d JOIN delivery_attempts a ON a.delivery_id=d.id AND a.generation=d.generation
			WHERE d.id=$1`, id, retryNumber).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("恢复或调度混用了三种计数 %v", err)
		}
		_, err = service.FinishExecution(ctx, lease, item.AttemptID, deliveryattempts.Result{Status: "failed", HTTPStatusCode: 503, ErrorMessage: "http_status"})
		if err != nil {
			t.Fatal(err)
		}
	}
	var exhausted bool
	err := c.pool.QueryRow(ctx, `SELECT status='dead_letter' AND retry_count=5 AND generation=7
		AND next_retry_at IS NULL AND locked_until IS NULL AND lock_token IS NULL
		AND (SELECT count(*)=6 AND bool_and(status='failed') FROM delivery_attempts WHERE delivery_id=d.id)
		AND (SELECT count(*)=7 AND bool_and(status='closed') FROM outbox_events WHERE delivery_id=d.id)
		FROM event_deliveries d WHERE id=$1`, id).Scan(&exhausted)
	if err != nil || !exhausted {
		t.Fatalf("五次重试耗尽后未进入死信终态 %v", err)
	}
}
