//go:build integration

package tests

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nico-hua/hooklane/internal/circuitbreaker"
	"github.com/nico-hua/hooklane/internal/dispatcher"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/ratelimit"
	"github.com/nico-hua/hooklane/internal/worker/executor"
	"github.com/redis/go-redis/v9"
)

// breakerConfig 用较少的样本触发阈值，不缩短探测执行期限。
func breakerConfig() circuitbreaker.Config {
	return circuitbreaker.Config{Window: 60 * time.Second, MinRequests: 4, FailureThreshold: 50, OpenDuration: 30 * time.Second, ProbeLease: 20 * time.Second}
}

// breakerState 检查只读脚本产出的状态和样本数，避免错误时把零值当作成功。
func breakerState(t *testing.T, b *circuitbreaker.Breaker, id, state string, total int64) circuitbreaker.Snapshot {
	t.Helper()
	s, err := b.Status(t.Context(), id)
	if err != nil || s.State != state || s.TotalRequests != total || (state == "open") != (s.OpenUntil != nil) {
		t.Fatalf("端点 %s 应为 %s 且有 %d 个样本，实际 %+v %v", id, state, total, s, err)
	}
	return s
}

// setBreakerTime 只修改隔离实例的到期时间，精确复现冷却结束和探测执行者崩溃。
func setBreakerTime(t *testing.T, rdb *redis.Client, id, field string) {
	t.Helper()
	if err := rdb.HSet(t.Context(), "hooklane:breaker:{"+id+"}:state", field, 1).Err(); err != nil {
		t.Fatal(err)
	}
}

// TestCircuitBreaker 验证滑动统计、状态版本、跨实例探测互斥和失去执行者后的恢复。
func TestCircuitBreaker(t *testing.T) {
	ctx := t.Context()
	rdb := newRelayRedis(t)
	cfg := breakerConfig()
	a := circuitbreaker.New(rdb, cfg)
	m := metrics.NewWorker()
	b := circuitbreaker.New(testBucketClient(t, rdb.Options().Addr), cfg).WithMetrics(m)
	const id = "alpha"
	// 多个正常请求在同一版本获准，部分请求会迟到。
	allow := func() circuitbreaker.Permit {
		t.Helper()
		p, err := a.Allow(ctx, id)
		if err != nil || !p.Allowed() {
			t.Fatalf("申请未通过 %v", err)
		}
		return p
	}
	// 模拟另一个实例收到回写结果。
	record := func(p circuitbreaker.Permit, success bool) {
		t.Helper()
		if err := b.Record(ctx, p, success); err != nil {
			t.Fatal(err)
		}
	}
	stale := allow()
	record(allow(), false)
	record(allow(), true)
	record(allow(), false)
	if s := breakerState(t, b, id, "closed", 3); s.FailureRate != 66.67 || s.SuccessCount != 1 || s.FailureCount != 2 {
		t.Fatal(s)
	}
	record(allow(), true)
	if s := breakerState(t, a, id, "open", 4); s.FailureRate != 50 {
		t.Fatal(s)
	}
	if p, err := b.Allow(ctx, id); err != nil || p.Wait <= 0 || p.Wait > cfg.OpenDuration || p.Allowed() || p.ProbeBusy {
		t.Fatalf("冷却未阻止请求 %v", err)
	}
	if p, err := b.Allow(ctx, "beta"); err != nil || !p.Allowed() || p.Probe() {
		t.Fatalf("跨端点污染 %v", err)
	}
	setBreakerTime(t, rdb, id, "open_until")
	breakerState(t, a, id, "half_open", 4)
	var wg sync.WaitGroup
	start := make(chan struct{})
	winners := make(chan circuitbreaker.Permit, 40)
	for i := range 40 {
		worker := []*circuitbreaker.Breaker{a, b}[i%2]
		// 两个连接池同时竞争，拒绝方必须区分忙碌与冷却。
		wg.Go(func() {
			<-start
			p, err := worker.Allow(ctx, id)
			if err != nil {
				t.Error(err)
				return
			}
			if p.Allowed() && p.Probe() {
				winners <- p
			} else if !p.ProbeBusy || p.Wait <= 0 {
				t.Error("探测拒绝原因错误")
			}
		})
	}
	close(start)
	wg.Wait()
	if len(winners) != 1 {
		t.Fatalf("同时获得 %d 个探测", len(winners))
	}
	crashed := <-winners
	setBreakerTime(t, rdb, id, "probe_until")
	record(crashed, true)
	next := allow()
	if !next.Probe() {
		t.Fatal("过期探测不应关闭熔断")
	}
	if err := b.Release(ctx, crashed); err != nil {
		t.Fatal(err)
	}
	record(crashed, true)
	if p, err := b.Allow(ctx, id); err != nil || !p.ProbeBusy {
		t.Fatalf("旧令牌覆盖当前探测 %v", err)
	}
	record(next, false)
	breakerState(t, a, id, "open", 5)
	if p, err := b.Allow(ctx, id); err != nil || p.Wait < 20*time.Second {
		t.Fatal("失败探测未重置冷却时间")
	}
	setBreakerTime(t, rdb, id, "open_until")
	released := allow()
	if err := a.Release(ctx, released); err != nil {
		t.Fatal(err)
	}
	final := allow()
	record(released, false)
	record(final, true)
	record(stale, false)
	record(next, false)
	breakerState(t, a, id, "closed", 0)
	if got := metricValue(t, m.Gatherer(), "hooklane_circuit_open_total"); got != 2 {
		t.Fatalf("只有首次触发与失败探测应各计一次熔断，实际 %v", got)
	}
	// 给隔离窗口放入一个刚越过左边界的秒桶，状态查询不写入，下一次上报应清除它。
	now, err := rdb.Time(ctx).Result()
	if err != nil {
		t.Fatal(err)
	}
	key := "hooklane:breaker:{alpha}:window"
	bucket := fmt.Sprintf("f%d", now.Unix()-60)
	if err := rdb.HSet(ctx, key, "last", now.Unix()-1, "width", 60, "failure", 9, bucket, 9).Err(); err != nil {
		t.Fatal(err)
	}
	breakerState(t, b, id, "closed", 0)
	if ok, err := rdb.HExists(ctx, key, bucket).Result(); err != nil || !ok {
		t.Fatal("只读状态查询改写了统计")
	}
	record(allow(), true)
	breakerState(t, b, id, "closed", 1)
	if ok, err := rdb.HExists(ctx, key, bucket).Result(); err != nil || ok {
		t.Fatal("未移除过期桶")
	}
	for _, key := range []string{key, "hooklane:breaker:{alpha}:state"} {
		if ttl, err := rdb.PTTL(ctx, key).Result(); err != nil || ttl <= 0 {
			t.Fatal("缺少过期时间")
		}
	}
}

// TestCircuitBreakerFlow 两个真实消费者通过临时队列投递，HTTP 503 触发熔断，冷却到期用延后投递探测。
func TestCircuitBreakerFlow(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	rdb := testBucketClient(t, c.cfg.Addr)
	c.router = routerWithBreaker(t, c.pool, c.key, c.secrets, circuitbreaker.NewReader(rdb))
	const target = "http://93.184.216.34/webhook"
	c.webhookTarget(ctx, t, target)
	path := c.base + "/endpoints"
	ep := pageJSON[endpointView](t, c.call(ctx, "GET", path, c.owner.token, ""), 1)[0]
	path += "/" + ep.ID
	c.createTask(ctx, t, "before-toggle")
	expectOrgStatus(t, c.call(ctx, "PATCH", path, c.owner.token, `{"circuit_breaker_enabled":true}`), 200, "")
	cfg := breakerConfig()
	cfg.MinRequests = 2
	cfg.OpenDuration = 4 * time.Second
	var calls atomic.Int32
	entered, resume := make(chan struct{}), make(chan struct{})
	// 第三次请求就是实际探测，暂停它以检查另一消费者没有并行投递。
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/webhook" || r.Header.Get("X-Hooklane-Signature") == "" {
			t.Error("未使用原始带签名的投递")
		}
		n := calls.Add(1)
		if n <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if n == 3 {
			close(entered)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(receiver.Close)
	policy := eventdeliveries.DefaultRetryPolicy()
	for range 2 {
		c.startProtectedConsumer(t, dispatcher.NewForTest(8*time.Second, 256, receiver.Listener.Addr().String()), policy, cfg, 5)
	}
	// 断言中途失败也要放行等待中的本地服务，避免测试清理阻塞。
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	// 以实际窗口和数据库状态作为同步条件，使用有界轮询推进到期的 Relay 任务。
	await := func(label string, ready func() bool) {
		t.Helper()
		ticker := time.NewTicker(30 * time.Millisecond)
		defer ticker.Stop()
		for {
			if ready() {
				return
			}
			if _, err := c.relay.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case <-ticker.C:
			case <-ctx.Done():
				t.Fatalf("等待%s超时，调用次数 %d", label, calls.Load())
			}
		}
	}
	// 由生产 HTTP 路由读取 Redis，避免测试绕过成员鉴权。
	status := func() circuitbreaker.Snapshot {
		t.Helper()
		return orgJSON[circuitbreaker.Snapshot](t, c.call(ctx, "GET", path+"/circuit-breaker", c.owner.token, ""), 200)
	}
	// 仅使用只读查询确认事务已经提交。
	count := func(query string) int {
		t.Helper()
		var n int
		if err := c.pool.QueryRow(ctx, query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	c.createTask(ctx, t, "second-failure")
	// 结果持久化后状态接口才应报告这两次失败。
	await("熔断", func() bool { return status().State == "open" })
	if s := status(); s.FailureRate != 100 || s.FailureCount != 2 || s.OpenUntil == nil {
		t.Fatal(s)
	}
	c.createTask(ctx, t, "deferred-a")
	c.createTask(ctx, t, "deferred-b")
	// 两条熔断延期都必须保持地址和签名快照、无尝试、无重试预算消耗。
	await("熔断延期", func() bool {
		return count(`SELECT count(*) FROM event_deliveries d JOIN outbox_events o
        ON o.delivery_id=d.id AND o.generation=d.generation WHERE d.status='pending' AND d.generation=2
        AND o.status='ready' AND o.available_at>clock_timestamp() AND d.retry_count=0
        AND d.signing_secret_id IS NOT NULL AND d.target_url='http://93.184.216.34/webhook'
        AND NOT EXISTS (SELECT 1 FROM delivery_attempts a WHERE a.delivery_id=d.id)`) == 2
	})
	if calls.Load() != 2 {
		t.Fatal("冷却期间发生请求")
	}
	// 等到新任务真正经过 Relay，再等待被拒绝的另一条投递完成第三代换代。
	await("探测请求", func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	})
	// 探测被占用的延期也不能创建尝试。
	await("探测互斥", func() bool {
		return count("SELECT count(*) FROM event_deliveries WHERE status='pending' AND generation>=3 AND retry_count=0") == 1
	})
	if calls.Load() != 3 || status().State != "half_open" || count("SELECT count(*) FROM delivery_attempts") != 3 {
		t.Fatal("半开期间发生重复请求")
	}
	release()
	// 其余投递在成功探测后重新走正常路径，成功探测本身清空窗口。
	await("恢复正常", func() bool {
		return count("SELECT count(*) FROM event_deliveries WHERE status='succeeded' AND retry_count=0") == 2 && status().SuccessCount == 1
	})
	if calls.Load() != 4 || status().State != "closed" || count("SELECT count(*) FROM delivery_attempts") != 4 ||
		count("SELECT count(*) FROM event_deliveries WHERE status='retry_scheduled' AND retry_count=1") != 2 {
		t.Fatal("恢复后请求或尝试数量错误")
	}
	c.checkWorkerMetric(t, "circuit_open_total", 1)
	c.checkWorkerMetric(t, "delivery_deferred_total", 2, "reason", "circuit_open")
	c.checkWorkerMetric(t, "retries_total", 2)
	c.checkWorkerMetric(t, "delivery_first_attempt_delay_seconds", 4)
	c.checkWorkerMetric(t, "delivery_duration_seconds", 4)
}

// breakerSender 在实际发送和结果回写之间注入统计连接故障，不影响数据库和队列。
type breakerSender struct {
	result            dispatcher.Result
	closeBeforeRecord *redis.Client
	calls             int
}

// Send 按测试场景返回结果，不访问公网。
func (s *breakerSender) Send(_ context.Context, _ dispatcher.Request) dispatcher.Result {
	s.calls++
	if s.closeBeforeRecord != nil {
		if err := s.closeBeforeRecord.Close(); err != nil {
			return dispatcher.Result{ErrorKind: "canceled"}
		}
	}
	return s.result
}

// TestCircuitBreakerGuards 验证限流和忽略结果归还探测、Redis 异常的保护性延期及结果回写后的统计隔离。
func TestCircuitBreakerGuards(t *testing.T) {
	c := newConsumerFixture(t)
	ctx := t.Context()
	path := c.base + "/endpoints"
	id := pageJSON[endpointView](t, c.call(ctx, "GET", path, c.owner.token, ""), 1)[0].ID
	path += "/" + id
	rdb := testBucketClient(t, c.cfg.Addr)
	cfg := breakerConfig()
	cfg.MinRequests = 1
	b := circuitbreaker.New(rdb, cfg)
	lim := ratelimit.New(rdb)
	service := eventdeliveries.NewService(c.pool)
	sender := &breakerSender{result: dispatcher.Result{StatusCode: 400, ErrorKind: "http_status"}}
	slots := c.testSlots(t)
	exec := executor.New(service, sender, c.secrets, lim, b, slots)
	expectOrgStatus(t, c.call(ctx, "PATCH", path, c.owner.token, `{"circuit_breaker_enabled":true,"rate_limit":1,"rate_limit_burst":1}`), 200, "")
	// 先批量领取各条首代，避免后续轮询把已经延期的任务当成新任务。
	claim := func(key string) eventdeliveries.Lease {
		t.Helper()
		row, _ := c.enqueueLeased(ctx, t, key)
		return c.claimAttemptLease(ctx, t, row.ID, row.DeliveryID, 1)
	}
	limited := claim("limited")
	if !limited.CircuitBreakerEnabled {
		t.Fatal("未获取熔断开关")
	}
	expectOrgStatus(t, c.call(ctx, "PATCH", path, c.owner.token, `{"rate_limit":0,"rate_limit_burst":0}`), 200, "")
	ignored, offline, after := claim("ignored"), claim("offline"), claim("after")
	p, err := b.Allow(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Record(ctx, p, false); err != nil {
		t.Fatal(err)
	}
	setBreakerTime(t, rdb, id, "open_until")
	if ok, _, err := lim.Allow(ctx, id, 1, 1); err != nil || !ok {
		t.Fatal("未拿到初始令牌")
	}
	if err := exec.Execute(ctx, limited); err != nil || sender.calls != 0 {
		t.Fatalf("探测未受到限流 %v", err)
	}
	c.checkDelayed(t, limited, 0, 0)
	if err := exec.Execute(ctx, ignored); err != nil || sender.calls != 1 {
		t.Fatalf("限流后未能再次探测 %v", err)
	}
	breakerState(t, b, id, "half_open", 1)
	pending, err := b.Allow(ctx, id)
	if err != nil || !pending.Probe() {
		t.Fatalf("400 未释放探测 %v", err)
	}
	if err := b.Release(ctx, pending); err != nil {
		t.Fatal(err)
	}
	broken := circuitbreaker.New(testBucketClient(t, "127.0.0.1:1"), cfg)
	if err := executor.New(service, sender, c.secrets, lim, broken, slots).Execute(ctx, offline); err != nil || sender.calls != 1 {
		t.Fatalf("Redis 故障仍放行 %v", err)
	}
	c.checkDelayed(t, offline, 0, 0)
	var delayed bool
	if err := c.pool.QueryRow(ctx, `SELECT o.available_at>=d.updated_at+interval '5 seconds' FROM event_deliveries d
        JOIN outbox_events o ON d.id=o.delivery_id AND o.generation=d.generation WHERE d.id=$1`, offline.Delivery.ID).Scan(&delayed); err != nil || !delayed {
		t.Fatal("熔断异常未保护性延期")
	}
	// 本次客户端将在发送时关闭。已提交的 200 必须正常确认，重复执行仍不能再次发送。
	temporary := c.cfg.NewClient()
	sender.closeBeforeRecord = temporary
	sender.result = dispatcher.Result{StatusCode: 200}
	late := executor.New(service, sender, c.secrets, lim, circuitbreaker.New(temporary, cfg), slots)
	if err := late.Execute(ctx, after); err != nil || sender.calls != 2 {
		t.Fatalf("统计失败导致投递报错 %v", err)
	}
	var done bool
	if err := c.pool.QueryRow(ctx, `SELECT d.status='succeeded' AND a.status='succeeded' AND o.status='closed'
        FROM event_deliveries d JOIN delivery_attempts a ON d.id=a.delivery_id JOIN outbox_events o ON d.id=o.delivery_id WHERE d.id=$1`, after.Delivery.ID).Scan(&done); err != nil || !done {
		t.Fatalf("统计失败影响提交 %v", err)
	}
	setBreakerTime(t, rdb, id, "probe_until")
	if err := exec.Execute(ctx, after); err != nil || sender.calls != 2 {
		t.Fatalf("重复投递 %v", err)
	}
	next, err := b.Allow(ctx, id)
	if err != nil || !next.Probe() {
		t.Fatal("失效执行租约未归还探测")
	}
}
