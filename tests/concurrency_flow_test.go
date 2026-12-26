//go:build integration

package tests

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nico-hua/hooklane/internal/dispatcher"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
)

// TestConcurrencyFlow 用两个独立消费者验证慢端点只占一个名额，同组织跨项目共享两个名额，其他组织仍可投递。
func TestConcurrencyFlow(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()

	c.webhookTarget(ctx, t, "http://93.184.216.34/slow")
	c.createTask(ctx, t, "slow-1")
	c.createTask(ctx, t, "slow-2")
	// 先建投递再修改配置，领取时应使用最新并发上限和原始地址快照。
	path := c.base + "/endpoints"
	ep := pageJSON[endpointView](t, c.call(ctx, "GET", path, c.owner.token, ""), 1)[0]
	expectOrgStatus(t, c.call(ctx, "PATCH", path+"/"+ep.ID, c.owner.token,
		`{"max_concurrency":1,"target_url":"http://93.184.216.34/moved"}`), 200, "")
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 2 {
		t.Fatalf("发布慢端点任务 %d 条，错误 %v", n, err)
	}

	// 提前创建第二批首代任务，使其到期时间早于稍后产生的延期任务。
	sibling, other := c, c
	project := projectResponse(t, c.call(ctx, "GET", c.base, c.owner.token, ""), 200)
	id := createdID(t, c.call(ctx, "POST", orgPath+"/"+project.OrganisationID+"/projects", c.owner.token, `{"name":"同组织第二项目"}`))
	sibling.base = projectBase(project.OrganisationID, id)
	c.subscribedEndpoint(ctx, t, sibling.base, sibling.owner.token,
		`{"name":"同组织端点","target_url":"http://93.184.216.34/sibling","max_concurrency":2}`, allEvents)
	sibling.createTask(ctx, t, "sibling-1")
	sibling.createTask(ctx, t, "sibling-2")
	owner, org, projectID := c.endpointProject(ctx, t, "concurrency@example.com")
	other.owner, other.base = owner, projectBase(org, projectID)
	c.subscribedEndpoint(ctx, t, other.base, other.owner.token,
		`{"name":"独立组织端点","target_url":"http://93.184.216.34/other"}`, allEvents)

	slowGate, siblingGate := make(chan struct{}), make(chan struct{})
	var slowCalls, siblingCalls, otherCalls atomic.Int32
	var seen sync.Map
	// 持有两个项目各自的首个请求，直到断言完成。测试中断时取消等待，避免阻塞消费者停机。
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Hooklane-Delivery-Id")
		if _, duplicate := seen.LoadOrStore(id, true); duplicate || id == "" || r.Header.Get("X-Hooklane-Signature") == "" {
			t.Error("投递重复或缺少标识、签名")
		}
		var gate <-chan struct{}
		switch r.URL.Path {
		case "/slow":
			slowCalls.Add(1)
			gate = slowGate
		case "/sibling":
			siblingCalls.Add(1)
			gate = siblingGate
		case "/other":
			otherCalls.Add(1)
		default:
			t.Errorf("未使用原始地址快照 %q", r.URL.Path)
		}
		if gate != nil {
			select {
			case <-gate:
			case <-ctx.Done():
				return
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	for range 2 {
		d := dispatcher.NewForTest(12*time.Second, 64, server.Listener.Addr().String())
		c.startProtectedConsumer(t, d, eventdeliveries.DefaultRetryPolicy(), breakerConfig(), 2)
	}

	// 只轮询已提交的状态，同时确认 HTTP 请求已经到达，避免用固定休眠猜测消费者进度。
	wait := func(stage string, ready func() bool) {
		t.Helper()
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for !ready() {
			select {
			case <-ticker.C:
			case <-ctx.Done():
				t.Fatalf("%s 阶段超时，各端点收到请求 %d/%d/%d", stage, slowCalls.Load(), siblingCalls.Load(), otherCalls.Load())
			}
		}
	}
	// 统计隔离数据库内的投递和尝试，确保延期没有消耗业务预算。
	count := func(query string) int {
		t.Helper()
		var n int
		if err := c.pool.QueryRow(ctx, query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const deferred = `SELECT count(*) FROM event_deliveries d
		JOIN outbox_events o1 ON o1.delivery_id=d.id AND o1.generation=d.generation-1
		JOIN outbox_events o2 ON o2.delivery_id=d.id AND o2.generation=d.generation
		WHERE d.status='pending' AND d.generation>=2 AND d.retry_count=0 AND d.next_retry_at IS NULL
		  AND d.lock_token IS NULL AND d.locked_until IS NULL AND o1.status='closed'
		  AND o2.status='ready' AND o2.available_at > o2.created_at
		  AND NOT EXISTS (SELECT 1 FROM delivery_attempts a WHERE a.delivery_id=d.id)`
	// 慢端点的第二条投递延期，组织仍有一个空闲名额。
	wait("端点并发上限", func() bool {
		return slowCalls.Load() == 1 && count(deferred) == 1
	})
	if n, err := c.relay.RunOnce(ctx); err != nil || n < 2 {
		t.Fatalf("发布跨项目任务 %d 条，错误 %v", n, err)
	}
	// 第二项目本身有两个名额，受组织总量限制只能用一个。
	wait("跨项目共享额度", func() bool {
		return siblingCalls.Load() == 1 && count(deferred) == 2
	})
	other.createTask(ctx, t, "other")
	if n, err := c.relay.RunOnce(ctx); err != nil || n == 0 {
		t.Fatalf("发布其他组织任务 %d 条，错误 %v", n, err)
	}
	// 确认第一组织两个名额都已占满后，第二组织仍可以独立完成。
	wait("组织隔离", func() bool {
		return otherCalls.Load() == 1 && count("SELECT count(*) FROM event_deliveries WHERE status='succeeded'") == 1
	})
	close(siblingGate)
	// 慢端点仍在等待时，同组织另一个项目的请求可以正常完成。
	wait("同组织端点独立完成", func() bool {
		return count("SELECT count(*) FROM event_deliveries WHERE generation=1 AND status='succeeded'") == 2
	})
	close(slowGate)
	// 继续按真实到期时间发布，所有任务最终只应执行一次。
	wait("释放后恢复投递", func() bool {
		if _, err := c.relay.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		return count("SELECT count(*) FROM event_deliveries WHERE status='succeeded'") == 5
	})
	if slowCalls.Load() != 2 || siblingCalls.Load() != 2 || otherCalls.Load() != 1 ||
		count("SELECT count(*) FROM outbox_events WHERE status <> 'closed'") != 0 ||
		count("SELECT count(*) FROM delivery_attempts") != 5 ||
		count(`SELECT count(*) FROM event_deliveries d JOIN delivery_attempts a ON a.delivery_id=d.id
			WHERE d.generation=a.generation AND d.retry_count=0 AND a.attempt_number=1 AND a.status='succeeded'`) != 5 {
		t.Fatal("并发延期后应分别收到 2、2、1 条请求，全部关闭调度且只执行首次尝试")
	}
}
