//go:build integration && experiment

package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nico-hua/hooklane/internal/dispatcher"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/worker/producer"
)

// TestRelayExperiment 用同一份负载比较生产版本，记录实际等待和吞吐量，不以性能阈值判断成败。
func TestRelayExperiment(t *testing.T) {
	runRelayExperiment(t, `{"QueueHighWatermark":4,"QueueLowWatermark":1}`)
}

// TestRelayExperimentDefaultWatermarks 用默认水位复测同一负载，观察不触发暂停时的组织轮转。
func TestRelayExperimentDefaultWatermarks(t *testing.T) {
	runRelayExperiment(t, `{"QueueHighWatermark":200,"QueueLowWatermark":100}`)
}

// runRelayExperiment 只改变水位参数，固定事件规模、端点处理时间和消费者并发。
func runRelayExperiment(t *testing.T, watermarks string) {
	const backlog = 30
	const serviceTime = 60 * time.Millisecond
	a := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	b := a
	owner, org, project := a.endpointProject(ctx, t, "relay-experiment@example.com")
	b.owner, b.base = owner, projectBase(org, project)
	b.subscribedEndpoint(ctx, t, b.base, owner.token, newEndpoint, allEvents)
	// 项目路径先含组织 UUID，固定让 A 的 UUID 排在 B 之前，避免两次实验的起始顺序不同。
	if a.base > b.base {
		a, b = b, a
	}
	path := a.base + "/endpoints"
	id := pageJSON[endpointView](t, a.call(ctx, "GET", path, a.owner.token, ""), 1)[0].ID
	expectOrgStatus(t, a.call(ctx, "PATCH", path+"/"+id, a.owner.token,
		`{"target_url":"http://93.184.216.34/a","max_concurrency":1}`), 200, "")
	b.webhookTarget(ctx, t, "http://93.184.216.34/b")
	for i := range backlog {
		a.createTask(ctx, t, fmt.Sprintf("experiment-a-%d", i))
	}

	// 旧版的配置结构会忽略新增水位字段，方便将同一个实验文件放在两个工作树中运行。
	cfg := producer.Config{
		BatchSize: 3, PublishConcurrency: 3, PollInterval: 100 * time.Millisecond,
		LeaseDuration: 30 * time.Second, PublishTimeout: 3 * time.Second,
	}
	if err := json.Unmarshal([]byte(watermarks), &cfg); err != nil {
		t.Fatal(err)
	}
	relay, err := producer.NewRelay(a.pool, a.client, cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	firstB := make(chan time.Time, 1)
	var seen sync.Map
	// 只给 A 模拟固定服务时间，B 的等待截至本地接收端开始处理请求。
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived := time.Now()
		id := r.Header.Get("X-Hooklane-Delivery-Id")
		if _, duplicate := seen.LoadOrStore(id, true); duplicate || id == "" {
			t.Error("投递重复或缺失 ID")
		}
		switch r.URL.Path {
		case "/a":
			timer := time.NewTimer(serviceTime)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-r.Context().Done():
				return
			}
		case "/b":
			select {
			case firstB <- arrived:
			default:
				t.Error("B 收到了多条投递")
			}
		default:
			t.Errorf("意外目标路径 %q", r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(target.Close)

	// 先预热一批 A，再提交 B。两版均在第二批发布后启动消费者，避免空队列轮询影响首次等待。
	started := time.Now()
	if n, err := relay.RunOnce(ctx); err != nil || n != cfg.BatchSize {
		t.Fatalf("首批发布 %d 条，错误 %v", n, err)
	}
	response := b.withIdempotencyKey("experiment-b").call(ctx, "POST", b.base+"/events", b.owner.token, paidEvent)
	accepted := time.Now()
	if event := eventResponse(t, response, http.StatusAccepted); event.MatchedCount != 1 {
		t.Fatal("小组织的事件应匹配一个端点")
	}
	if n, err := relay.RunOnce(ctx); err != nil || n == 0 {
		t.Fatalf("第二批发布 %d 条，错误 %v", n, err)
	}
	info, err := a.inspector.GetQueueInfo(queue.QueueName)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("A=%d B=1 A服务时间=%s 消费并发=2 第二批结束后 Pending=%d Relay=%+v", backlog, serviceTime, info.Pending, cfg)
	stopped := make(chan struct{})
	// 使用正式的轮询、背压和发布逻辑，消费者和 Relay 并发运行。
	go func() {
		defer close(stopped)
		relay.Run(ctx)
	}()
	// 出错或超时时也要等 Relay 退出后才能关闭共享连接池。
	defer func() {
		cancel()
		<-stopped
	}()
	a.startWebhookConsumer(t, dispatcher.NewForTest(5*time.Second, 64, target.Listener.Addr().String()))

	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	const total = backlog + 1
	for {
		select {
		case <-ctx.Done():
			t.Fatal("等待所有投递成功超时")
		case <-ticker.C:
		}
		var done, failed int
		err := a.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'succeeded'),
			count(*) FILTER (WHERE status = 'dead_letter' OR retry_count <> 0) FROM event_deliveries`).Scan(&done, &failed)
		if err != nil || failed != 0 {
			t.Fatalf("投递出现异常，成功 %d 条，重试或死信 %d 条，错误 %v", done, failed, err)
		}
		if done == total {
			break
		}
	}
	elapsed := time.Since(started)
	var attempts, generations, extra, unclosed int
	err = a.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM delivery_attempts),
		(SELECT sum(generation-1) FROM event_deliveries),
		count(*) FILTER (WHERE generation > 1), count(*) FILTER (WHERE status <> 'closed')
		FROM outbox_events`).Scan(&attempts, &generations, &extra, &unclosed)
	if err != nil || attempts != total || generations != extra || unclosed != 0 {
		t.Fatalf("尝试 %d 次，换代 %d 次，额外 Outbox %d 条，未关闭 %d 条，错误 %v", attempts, generations, extra, unclosed, err)
	}
	select {
	case received := <-firstB:
		t.Logf("B 首次等待=%s Outbox 换代=%d 成功=%d 总耗时=%s 吞吐量=%.3f 条/秒", received.Sub(accepted), extra, total, elapsed, float64(total)/elapsed.Seconds())
	default:
		t.Fatal("小组织投递未到达")
	}
}
