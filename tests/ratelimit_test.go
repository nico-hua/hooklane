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

	"github.com/nico-hua/hooklane/internal/dispatcher"
	"github.com/nico-hua/hooklane/internal/ratelimit"
	"github.com/redis/go-redis/v9"
)

// testBucketClient 为各消费者创建独立连接池，只连接夹具的 Redis 实例。
func testBucketClient(t *testing.T, addr string) *redis.Client {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: addr, MaxRetries: -1, ContextTimeoutEnabled: true})
	// 测试退出时在 Redis 容器销毁前释放限流连接。
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	return client
}

// testLimiter 不同消费者各自持有连接池，令牌余额只通过共享的 Redis 协调。
func (c consumerFixture) testLimiter(t *testing.T) *ratelimit.Limiter {
	t.Helper()
	return ratelimit.New(testBucketClient(t, c.cfg.Addr))
}

// TestEndpointBucket 用真实 Redis 核对桶容量、小数累积、时钟、容量变更和多连接并发扣减。
func TestEndpointBucket(t *testing.T) {
	admin := newRelayRedis(t)
	ctx := t.Context()
	a := ratelimit.New(admin)
	b := ratelimit.New(testBucketClient(t, admin.Options().Addr))
	const key = "hooklane:ratelimit:endpoint:{a}"
	// 每次拒绝都必须得到非零等待建议，不能向调用方泄漏负数。
	check := func(id string, rate, burst int32, want bool) time.Duration {
		t.Helper()
		ok, wait, err := a.Allow(ctx, id, rate, burst)
		if err != nil || ok != want || (wait == 0) != ok || wait < 0 || wait > time.Second {
			t.Fatalf("端点 %s 允许 %v，等待 %v，错误 %v", id, ok, wait, err)
		}
		return wait
	}
	check("a", 1, 100, true)
	if n, err := admin.HGet(ctx, key, "tokens").Float64(); err != nil || n != 99 {
		t.Fatalf("首次未从满桶扣减 %v %v", n, err)
	}
	if ttl, err := admin.PTTL(ctx, key).Result(); err != nil || ttl < 100*time.Second {
		t.Fatalf("桶可能提前过期 %v %v", ttl, err)
	}
	check("a", 1, 2, true)
	check("a", 1, 2, true)
	check("a", 1, 2, false)
	check("b", 1, 1, true)
	// 调整独立夹具中的时间戳，直接验证间隔补充，避免用固定休眠猜测 Redis 时间。
	now, err := admin.Time(ctx).Result()
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.HSet(ctx, key, "tokens", "0.25", "last_refill_time", now.UnixMicro()-250000).Err(); err != nil {
		t.Fatal(err)
	}
	if wait := check("a", 1, 2, false); wait > 500*time.Millisecond {
		t.Fatalf("小数令牌未保留 %v", wait)
	}
	if err := admin.HSet(ctx, key, "last_refill_time", now.UnixMicro()-20000000).Err(); err != nil {
		t.Fatal(err)
	}
	check("a", 2, 2, true)
	check("a", 2, 2, true)
	check("a", 2, 2, false)

	var wg sync.WaitGroup
	var grants atomic.Int32
	start := make(chan struct{})
	for i := range 40 {
		limiter := []*ratelimit.Limiter{a, b}[i%2]
		// 两个独立连接池同一时刻竞争一个新端点的五枚令牌。
		wg.Go(func() {
			<-start
			ok, _, err := limiter.Allow(ctx, "shared", 1, 5)
			if err != nil {
				t.Error(err)
			} else if ok {
				grants.Add(1)
			}
		})
	}
	before, err := admin.Time(ctx).Result()
	if err != nil {
		t.Fatal(err)
	}
	close(start)
	wg.Wait()
	after, err := admin.Time(ctx).Result()
	if err != nil || grants.Load() < 5 || grants.Load() > 5+int32(after.Sub(before)/time.Second) {
		t.Fatalf("并发放行量错误 %d %v", grants.Load(), err)
	}
}

// TestRateLimitedDelivery 并发创建二十条真实投递，在两组 Asynq 消费者和本地 HTTP 接收端核对共享的 5 QPS 预算。
func TestRateLimitedDelivery(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	c.webhookTarget(ctx, t, "http://93.184.216.34/original")
	const count = 20
	var wg sync.WaitGroup
	var responses [count]*httptest.ResponseRecorder
	for i := range count {
		// 同一端点匹配内容相同但幂等键各不相同的事件。
		wg.Go(func() {
			responses[i] = c.withIdempotencyKey(fmt.Sprintf("limited-%d", i)).call(ctx, "POST", c.base+"/events", c.owner.token, paidEvent)
		})
	}
	wg.Wait()
	for _, r := range responses {
		eventResponse(t, r, 202)
	}
	// 事件已经创建，领取时才应读取限流参数，旧地址仍必须来自原始快照。
	path := c.base + "/endpoints"
	endpoint := pageJSON[endpointView](t, c.call(ctx, "GET", path, c.owner.token, ""), 1)[0]
	expectOrgStatus(t, c.call(ctx, "PATCH", path+"/"+endpoint.ID, c.owner.token,
		`{"target_url":"http://93.184.216.34/changed","rate_limit":5,"rate_limit_burst":5}`), 200, "")
	admin := testBucketClient(t, c.cfg.Addr)
	for published := 0; published < count; {
		n, err := c.relay.RunOnce(ctx)
		if err != nil || n == 0 {
			t.Fatalf("发布首代任务失败 %v", err)
		}
		published += n
	}
	var mu sync.Mutex
	seen := make(map[string]bool)
	var start time.Time
	// 每次实际到达都用同一 Redis 的时间对照累计上限。只接收测试拨号转发的请求。
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		id := r.Header.Get("X-Hooklane-Delivery-Id")
		if seen[id] || id == "" || r.URL.Path != "/original" || r.Header.Get("X-Hooklane-Signature") == "" {
			t.Error("投递重复、快照或签名错误")
		}
		seen[id] = true
		now, err := admin.Time(r.Context()).Result()
		if err != nil || len(seen) > 5+int(now.Sub(start)/(200*time.Millisecond)) {
			t.Errorf("累计放行超出预算 %d，经过 %v，错误 %v", len(seen), now.Sub(start), err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	mu.Lock()
	var err error
	start, err = admin.Time(ctx).Result()
	mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		c.startWebhookConsumer(t, dispatcher.NewForTest(3*time.Second, 64, server.Listener.Addr().String()))
	}
	ticker := time.NewTicker(30 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := c.relay.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		var done int
		if err := c.pool.QueryRow(ctx, "SELECT count(*) FROM event_deliveries WHERE status='succeeded'").Scan(&done); err != nil {
			t.Fatal(err)
		}
		if done == count {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("超时，已完成 %d 条", done)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	var valid bool
	err = c.pool.QueryRow(ctx, `SELECT count(*)=20 AND bool_and(d.retry_count=0 AND a.attempt_number=1 AND
        a.status='succeeded' AND d.generation=a.generation) AND max(d.generation)>1 AND
        (SELECT count(*) FROM delivery_attempts)=20 AND
        (SELECT bool_and(status='closed') FROM outbox_events) AND
        (SELECT count(*) FROM outbox_events)=sum(d.generation)
        FROM event_deliveries d JOIN delivery_attempts a ON a.delivery_id=d.id`).Scan(&valid)
	if err != nil || !valid || len(seen) != count {
		t.Fatalf("投递、尝试或限流换代不正确，接收 %d 条，错误 %v", len(seen), err)
	}
}
