//go:build integration

package tests

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nico-hua/hooklane/internal/circuitbreaker"
	"github.com/nico-hua/hooklane/internal/concurrency"
	"github.com/nico-hua/hooklane/internal/dispatcher"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/ratelimit"
	"github.com/nico-hua/hooklane/internal/worker/executor"
)

// TestConcurrencyPermits 使用两个连接池同时竞争，并确认两级额度全部取得或全部不占用。
func TestConcurrencyPermits(t *testing.T) {
	rdb := newRelayRedis(t)
	ctx := t.Context()
	a := concurrency.New(rdb, 3, time.Minute)
	b := concurrency.New(testBucketClient(t, rdb.Options().Addr), 3, time.Minute)
	start := make(chan struct{})
	var workers sync.WaitGroup
	var permits [32]concurrency.Permit
	var errs [32]error
	for i := range permits {
		// 等待所有申请发起后再放行，成功的许可在核对上限前不释放。
		workers.Go(func() {
			<-start
			worker := []*concurrency.Limiter{a, b}[i%2]
			permits[i], errs[i] = worker.Acquire(ctx, "org", "slow", 2)
		})
	}
	close(start)
	workers.Wait()
	var granted []concurrency.Permit
	for i, err := range errs {
		switch err {
		case nil:
			granted = append(granted, permits[i])
		case concurrency.ErrEndpointFull:
		default:
			t.Fatalf("申请 %d 意外失败 %v", i, err)
		}
	}
	if len(granted) != 2 {
		t.Fatalf("同一端点获得 %d 个许可", len(granted))
	}
	// 缩小上限不得抢占在途投递，也不应因拒绝请求而占用剩余的组织额度。
	if _, err := a.Acquire(ctx, "org", "slow", 1); err != concurrency.ErrEndpointFull {
		t.Fatalf("下调上限仍放行 %v", err)
	}
	third, err := b.Acquire(ctx, "org", "fast", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Acquire(ctx, "org", "other", 1); err != concurrency.ErrOrganisationFull {
		t.Fatalf("未遵守组织上限 %v", err)
	}
	if err := granted[0].Release(ctx); err != nil {
		t.Fatal(err)
	}
	replacement, err := b.Acquire(ctx, "org", "other", 1)
	if err != nil {
		t.Fatalf("拒绝后端点额度被占用 %v", err)
	}
	if err := granted[0].Release(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Acquire(ctx, "org", "slow", 2); err != concurrency.ErrOrganisationFull {
		t.Fatalf("重复释放误删其他任务的额度 %v", err)
	}
	for _, p := range []concurrency.Permit{third, replacement, granted[1]} {
		if err := p.Release(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// 模拟两个版本的进程使用不同租期。短租期不能让整个键早于长租期到期。
	long, err := a.Acquire(ctx, "org", "slow", 2)
	if err != nil {
		t.Fatal(err)
	}
	short, err := concurrency.New(rdb, 3, 250*time.Millisecond).Acquire(ctx, "org", "slow", 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"hooklane:concurrency:{org}:organisation", "hooklane:concurrency:{org}:endpoint:slow"} {
		if ttl, err := rdb.PTTL(ctx, key).Result(); err != nil || ttl < 50*time.Second || ttl > 62*time.Second {
			t.Fatalf("许可键的过期时间异常 %v %v", ttl, err)
		}
	}
	// 不主动归还短租约，等待 Redis 时钟使其失效，再验证迟到释放不会删除替代许可。
	deadline, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		replacement, err = b.Acquire(deadline, "org", "slow", 2)
		if err == nil {
			break
		}
		if err != concurrency.ErrEndpointFull {
			t.Fatal(err)
		}
		select {
		case <-ticker.C:
		case <-deadline.Done():
			t.Fatal("短租约到期后未恢复额度")
		}
	}
	if err := short.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Acquire(ctx, "org", "slow", 2); err != concurrency.ErrEndpointFull {
		t.Fatalf("过期许可影响同一端点的有效许可 %v", err)
	}
	if err := long.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if err := replacement.Release(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestConcurrencyGuards 核对半开探测、令牌桶、任务取消和 Redis 故障均不会错误占用并发额度或重复投递。
func TestConcurrencyGuards(t *testing.T) {
	c := newConsumerFixture(t)
	ctx := t.Context()
	path := c.base + "/endpoints"
	id := pageJSON[endpointView](t, c.call(ctx, "GET", path, c.owner.token, ""), 1)[0].ID
	path += "/" + id
	rdb := testBucketClient(t, c.cfg.Addr)
	service := eventdeliveries.NewService(c.pool).WithMetrics(c.workerMetrics)
	slots := concurrency.New(rdb, 5, time.Minute)
	// 先领取所有测试投递，保证每次 Relay 只处理预期的首代任务。
	claim := func(key string) eventdeliveries.Lease {
		t.Helper()
		row, _ := c.enqueueLeased(ctx, t, key)
		return c.claimAttemptLease(ctx, t, row.ID, row.DeliveryID, 1)
	}
	canceled, after := claim("cancel-slot"), claim("release-offline")
	expectOrgStatus(t, c.call(ctx, "PATCH", path, c.owner.token, `{"max_concurrency":1,"circuit_breaker_enabled":true,"rate_limit":1,"rate_limit_burst":1}`), 200, "")
	busy, offline, limited := claim("busy"), claim("slots-offline"), claim("no-token")
	cfg := breakerConfig()
	cfg.MinRequests = 1
	b := circuitbreaker.New(rdb, cfg)
	p, err := b.Allow(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Record(ctx, p, false); err != nil {
		t.Fatal(err)
	}
	setBreakerTime(t, rdb, id, "open_until")
	lim := ratelimit.New(rdb)
	sender := &attemptSender{}
	exec := executor.New(service, sender, c.secrets, lim, b, slots)
	held, err := slots.Acquire(ctx, busy.OrganisationID, id, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.Execute(ctx, busy); err != nil {
		t.Fatal(err)
	}
	c.checkDelayed(t, busy, 0, 0)
	if err := held.Release(ctx); err != nil {
		t.Fatal(err)
	}
	broken := concurrency.New(testBucketClient(t, "127.0.0.1:1"), 5, time.Minute)
	if err := executor.New(service, sender, c.secrets, lim, b, broken).Execute(ctx, offline); err != nil {
		t.Fatal(err)
	}
	c.checkDelayed(t, offline, 0, 0)
	var protected bool
	if err := c.pool.QueryRow(ctx, `SELECT o.available_at>=d.updated_at+interval '5 seconds' FROM event_deliveries d
		JOIN outbox_events o ON o.delivery_id=d.id AND o.generation=d.generation WHERE d.id=$1`, offline.Delivery.ID).Scan(&protected); err != nil || !protected {
		t.Fatalf("并发服务异常未保护性延期 %v", err)
	}
	if n, err := rdb.Exists(ctx, "hooklane:ratelimit:endpoint:{"+id+"}").Result(); err != nil || n != 0 {
		t.Fatalf("并发拒绝不应触碰限流桶 %v", err)
	}
	if ok, _, err := lim.Allow(ctx, id, 1, 1); err != nil || !ok {
		t.Fatal("未拿到首枚令牌")
	}
	if err := exec.Execute(ctx, limited); err != nil || sender.calls.Load() != 0 {
		t.Fatalf("受保护的投递意外执行 %v", err)
	}
	c.checkDelayed(t, limited, 0, 0)
	for _, reason := range []string{"endpoint_concurrency", "concurrency_unavailable", "rate_limited"} {
		c.checkWorkerMetric(t, "delivery_deferred_total", 1, "reason", reason)
	}
	c.checkWorkerMetric(t, "delivery_first_attempt_delay_seconds", 0)
	c.checkWorkerMetric(t, "retries_total", 0)
	next, err := b.Allow(ctx, id)
	if err != nil || !next.Probe() {
		t.Fatalf("延期未归还探测资格 %v", err)
	}
	if err := b.Release(ctx, next); err != nil {
		t.Fatal(err)
	}
	// 以组织和端点上限均为一的申请检查两级许可都已归还。
	checkFree := func() {
		t.Helper()
		probe, err := concurrency.New(rdb, 1, time.Minute).Acquire(ctx, busy.OrganisationID, id, 1)
		if err != nil {
			t.Fatalf("并发许可泄漏 %v", err)
		}
		if err := probe.Release(ctx); err != nil {
			t.Fatal(err)
		}
	}
	checkFree()
	sender.started = make(chan struct{})
	task, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	// 在请求已经进入发送阶段后取消，清理操作仍需能独立访问 Redis。
	go func() { done <- exec.Execute(task, canceled) }()
	select {
	case <-sender.started:
		cancel()
	case <-task.Done():
		t.Fatal("未进入投递")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("取消结果 %v", err)
	}
	checkFree()
	c.expireAttemptLease(ctx, t, canceled)
	if rows, err := service.RecoverExpired(ctx, 1); err != nil || len(rows) != 1 || rows[0].Generation != 2 {
		t.Fatalf("取消后执行租约无法恢复 %v", err)
	}
	// 只断开本次并发组件的连接，已保存的投递结果不应被释放错误覆盖。
	temporary := c.cfg.NewClient()
	late := &breakerSender{result: dispatcher.Result{StatusCode: 200}, closeBeforeRecord: temporary}
	if err := executor.New(service, late, c.secrets, lim, b, concurrency.New(temporary, 5, time.Minute)).Execute(ctx, after); err != nil || late.calls != 1 {
		t.Fatalf("释放异常导致投递失败 %v", err)
	}
	var status string
	if err := c.pool.QueryRow(ctx, "SELECT status FROM event_deliveries WHERE id=$1", after.Delivery.ID).Scan(&status); err != nil || status != "succeeded" {
		t.Fatalf("释放异常改变投递结果 %q %v", status, err)
	}
}
