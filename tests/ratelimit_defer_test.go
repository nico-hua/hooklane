//go:build integration

package tests

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/delivery_attempts"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/ratelimit"
	"github.com/nico-hua/hooklane/internal/worker/executor"
)

const singleToken = `{"rate_limit":1,"rate_limit_burst":1}`

// TestRateLimitDeferral 模拟 Redis 无法连接和新调度写入失败，验证租约保护、保守延期与原子回滚。
func TestRateLimitDeferral(t *testing.T) {
	c := newConsumerFixture(t)
	ctx := t.Context()
	row, _ := c.enqueueLeased(ctx, t, "defer")
	var endpoint string
	if err := c.pool.QueryRow(ctx, "SELECT endpoint_id::text FROM event_deliveries WHERE id=$1", row.DeliveryID).Scan(&endpoint); err != nil {
		t.Fatal(err)
	}
	expectOrgStatus(t, c.call(ctx, "PATCH", c.base+"/endpoints/"+endpoint, c.owner.token, singleToken), 200, "")
	lease := c.claimAttemptLease(ctx, t, row.ID, row.DeliveryID, 1)
	if lease.RateLimit != 1 || lease.RateLimitBurst != 1 {
		t.Fatal("领取未获得最新限流配置")
	}
	service := eventdeliveries.NewService(c.pool).WithMetrics(c.workerMetrics)
	probe := &attemptSender{}
	// 只有限流连接不可用，临时 Asynq 仍运行在独立 Redis 容器中。
	unavailable := ratelimit.New(testBucketClient(t, "127.0.0.1:1"))
	exec := executor.New(service, probe, c.secrets, unavailable, nil, c.testSlots(t))
	if _, err := c.pool.Exec(ctx, "ALTER TABLE outbox_events ADD CONSTRAINT deny_deferred CHECK (generation=1)"); err != nil {
		t.Fatal(err)
	}
	if err := exec.Execute(ctx, lease); err == nil {
		t.Fatal("延期写入失败未上报执行中断")
	}
	var ok bool
	err := c.pool.QueryRow(ctx, `SELECT d.status='processing' AND d.lock_token=$1 AND d.generation=1 AND
        o.status='leased' AND o.lock_token=$2 AND (SELECT count(*)=0 FROM delivery_attempts)
        FROM event_deliveries d JOIN outbox_events o ON o.delivery_id=d.id`, lease.LockToken, row.LockToken).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("延期事务失败后未保留原始租约 %v", err)
	}
	if _, err := c.pool.Exec(ctx, "ALTER TABLE outbox_events DROP CONSTRAINT deny_deferred"); err != nil {
		t.Fatal(err)
	}
	forged := lease
	forged.LockToken = row.LockToken
	if err := service.DeferDelivery(ctx, forged, time.Second, eventdeliveries.RateLimited); err != nil {
		t.Fatal(err)
	}
	if err := exec.Execute(ctx, lease); err != nil {
		t.Fatal(err)
	}
	if err := service.DeferDelivery(ctx, lease, time.Second, eventdeliveries.RateLimited); err != nil {
		t.Fatal(err)
	}
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 0 {
		t.Fatalf("未到期的限流任务被发布 %d %v", n, err)
	}
	err = c.pool.QueryRow(ctx, `SELECT d.status='pending' AND d.retry_count=0 AND d.generation=2
        AND d.lock_token IS NULL AND d.locked_until IS NULL AND d.next_retry_at IS NULL
        AND o.status='ready' AND o.available_at >= d.updated_at + interval '5 seconds'
        AND d.xmin=o.xmin AND old.xmin=d.xmin AND old.status='closed' AND old.lock_token IS NULL
        AND (SELECT count(*)=0 FROM delivery_attempts) AND (SELECT count(*)=2 FROM outbox_events)
        FROM event_deliveries d JOIN outbox_events o ON o.delivery_id=d.id AND o.generation=d.generation
        JOIN outbox_events old ON old.delivery_id=d.id AND old.generation=1`).Scan(&ok)
	if err != nil || !ok || probe.calls.Load() != 0 {
		t.Fatalf("Redis 故障未保守延期 %v", err)
	}
	// 故障恢复取得新一代执行权后仍应限流，租约过期的旧请求不得更改它。
	second, _ := c.enqueueLeased(ctx, t, "expire")
	expired := c.claimAttemptLease(ctx, t, second.ID, second.DeliveryID, 1)
	c.expireAttemptLease(ctx, t, expired)
	if err := service.DeferDelivery(ctx, expired, time.Second, eventdeliveries.RateLimited); err != nil {
		t.Fatal(err)
	}
	recovered := c.recoverAttemptLease(ctx, t, expired)
	if err := exec.Execute(ctx, recovered); err != nil {
		t.Fatal(err)
	}
	c.checkDelayed(t, recovered, 0, 0)
	// 两次不可用延期已提交，写入失败、假令牌、重复提交及过期租约均不计数。
	c.checkWorkerMetric(t, "delivery_deferred_total", 2, "reason", "limiter_unavailable")
	c.checkWorkerMetric(t, "delivery_deferred_total", 0, "reason", "rate_limited")
}

// checkDelayed 验证被限流的一代没有新增执行尝试、没有消耗预算，旧任务已关闭且新任务有延迟。
func (c consumerFixture) checkDelayed(t *testing.T, lease eventdeliveries.Lease, retries, attempts int) {
	t.Helper()
	var ok bool
	err := c.pool.QueryRow(t.Context(), `SELECT d.status='pending' AND d.generation=$2 AND d.retry_count=$3
        AND d.next_retry_at IS NULL AND d.locked_until IS NULL AND d.lock_token IS NULL
        AND (SELECT count(*) FROM delivery_attempts a WHERE a.delivery_id=d.id)=$4
        AND old.status='closed' AND o.status='ready' AND o.available_at>=d.updated_at+interval '100 milliseconds'
        FROM event_deliveries d JOIN outbox_events old ON old.delivery_id=d.id AND old.generation=d.generation-1
        JOIN outbox_events o ON o.delivery_id=d.id AND o.generation=d.generation WHERE d.id=$1`,
		lease.Delivery.ID, lease.Generation+1, retries, attempts).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("第 %d 代延迟状态或尝试预算不符 %v", lease.Generation, err)
	}
}

// TestRateLimitRetryReplay 首次失败后启用限流，核对自动重试、关闭限流后的放行和手动重放。
func TestRateLimitRetryReplay(t *testing.T) {
	c := newConsumerFixture(t)
	ctx := t.Context()
	first, _ := c.failForRetry(ctx, t, "retry-limit")
	endpoint := first.Delivery.EndpointID
	path := c.base + "/endpoints/" + endpoint
	service := eventdeliveries.NewService(c.pool)
	limiter := c.testLimiter(t)
	probe := &attemptSender{}
	exec := executor.New(service, probe, c.secrets, limiter, nil, c.testSlots(t))
	// 仅提前到期时间，仍由业务调度器生成重试任务。
	if _, err := c.pool.Exec(ctx, "UPDATE event_deliveries SET next_retry_at=clock_timestamp()"); err != nil {
		t.Fatal(err)
	}
	scheduler := c.newRetryScheduler(t, eventdeliveries.DefaultRetryPolicy(), 1)
	if n, err := scheduler.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("到期重试调度失败 %d %v", n, err)
	}
	// 从实际发布的新任务取得标识，避免通过内存推测下一代 Outbox ID。
	claim := func(generation int32) eventdeliveries.Lease {
		t.Helper()
		if n, err := c.relay.RunOnce(ctx); err != nil || n != 1 {
			t.Fatalf("第 %d 代发布失败 %v", generation, err)
		}
		var outboxID, deliveryID pgtype.UUID
		if err := c.pool.QueryRow(ctx, "SELECT id, delivery_id FROM outbox_events WHERE generation=$1 AND status='published'", generation).Scan(&outboxID, &deliveryID); err != nil {
			t.Fatal(err)
		}
		return c.claimAttemptLease(ctx, t, outboxID, deliveryID, generation)
	}
	// 先占用唯一令牌，再进入正式执行器验证本代未被发送。
	deny := func(generation int32, retries, attempts int) {
		t.Helper()
		expectOrgStatus(t, c.call(ctx, "PATCH", path, c.owner.token, singleToken), 200, "")
		lease := claim(generation)
		if _, _, err := limiter.Allow(ctx, endpoint, 1, 1); err != nil {
			t.Fatal(err)
		}
		if err := exec.Execute(ctx, lease); err != nil || probe.calls.Load() != 0 {
			t.Fatalf("被限流任务发生发送 %v", err)
		}
		c.checkDelayed(t, lease, retries, attempts)
	}
	deny(2, 1, 1)
	expectOrgStatus(t, c.call(ctx, "PATCH", path, c.owner.token, `{"rate_limit":0,"rate_limit_burst":0}`), 200, "")
	if _, err := c.pool.Exec(ctx, "UPDATE outbox_events SET available_at=clock_timestamp() WHERE generation=3"); err != nil {
		t.Fatal(err)
	}
	third := claim(3)
	if third.RateLimit != 0 || third.RateLimitBurst != 0 {
		t.Fatal("关闭限流后仍使用旧配置")
	}
	item, started, err := service.StartExecution(ctx, third)
	if err != nil || !started {
		t.Fatalf("延期后未能开始尝试 %v", err)
	}
	if saved, err := service.FinishExecution(ctx, third, item.AttemptID, deliveryattempts.Result{Status: "failed", HTTPStatusCode: 400, ErrorMessage: "http_status"}); err != nil || !saved {
		t.Fatal(err)
	}
	expectOrgStatus(t, c.call(ctx, "POST", c.base+"/deliveries/"+first.Delivery.ID+"/replay", c.owner.token, `{"generation":3}`), 202, "")
	deny(4, 0, 2)
}
