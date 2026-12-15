//go:build integration

package tests

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/nico-hua/hooklane/internal/dispatcher"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
)

// TestDeliveryManagement 核对项目组合筛选、同一时间的稳定排序和死信重放并发保护。
func TestDeliveryManagement(t *testing.T) {
	ctx := t.Context()
	f := newOrgFixture(t)
	owner, org, project := f.endpointProject(ctx, t, "delivery-owner@example.com")
	base := projectBase(org, project)
	endpoint, _ := f.subscribedEndpoint(ctx, t, base, owner.token, newEndpoint, allEvents)
	f.subscribedEndpoint(ctx, t, base, owner.token, `{"name":"备用","target_url":"https://example.com/backup"}`, allEvents)
	for i, body := range []string{paidEvent, paidEvent, `{"event_type":"Order.paid","data":{}}`, paidEvent} {
		eventResponse(t, f.withIdempotencyKey(fmt.Sprint(i)).call(ctx, "POST", base+"/events", owner.token, body), 202)
	}
	path := base + "/deliveries"
	// 把两条同名事件的目标投递排在同一时刻，其余行分别只匹配部分条件。
	var ids []string
	err := f.pool.QueryRow(ctx, `WITH subset AS (
        SELECT d.id FROM event_deliveries d JOIN events ev ON ev.id=d.event_id
        WHERE d.endpoint_id=$1 AND ev.event_type='order.paid' ORDER BY d.id LIMIT 2
    ), changed AS (
        UPDATE event_deliveries SET status='dead_letter', retry_count=5,created_at=now()
        WHERE id IN (SELECT id FROM subset) RETURNING id
    ) SELECT array_agg(id::text ORDER BY id DESC) FROM changed`, endpoint).Scan(&ids)
	if err != nil || len(ids) != 2 {
		t.Fatalf("准备投递失败 %v", err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE outbox_events SET status='closed' WHERE delivery_id IN (SELECT id FROM event_deliveries WHERE status='dead_letter')`); err != nil {
		t.Fatal(err)
	}
	query := "?status=dead_letter&endpoint_id=" + endpoint + "&event_type=order.paid&limit=1"
	for i, id := range ids {
		rows := pageJSON[map[string]any](t, f.call(ctx, "GET", path+query+fmt.Sprintf("&offset=%d", i), owner.token, ""), 2)
		got := orgJSON[map[string]any](t, f.call(ctx, "GET", path+"/"+id, owner.token, ""), 200)
		if len(rows) != 1 || len(got) != 13 || !reflect.DeepEqual(rows[0], got) || got["id"] != id ||
			got["event_type"] != "order.paid" || got["retry_count"] != float64(5) || got["status"] != "dead_letter" {
			t.Fatal("筛选、排序或详情不一致")
		}
	}
	for filter, total := range map[string]int{"": 8, "?status=pending": 6, "?endpoint_id=" + endpoint: 4, "?event_type=Order.paid": 2,
		"?status=pending&endpoint_id=" + endpoint + "&event_type=order.paid": 1, "?status=succeeded": 0} {
		if got := pageJSON[deliveryView](t, f.call(ctx, "GET", path+filter, owner.token, ""), total); got == nil || len(got) != total {
			t.Fatalf("条件 %s 的投递数量不正确", filter)
		}
	}
	if rows := pageJSON[deliveryView](t, f.call(ctx, "GET", path+query+"&offset=2", owner.token, ""), 2); rows == nil || len(rows) != 0 {
		t.Fatal("末页之后应为空数组")
	}
	for _, q := range []string{"status=invalid", "status=processing&status=pending", "endpoint_id=bad", "endpoint_id=" + endpoint + "&endpoint_id=" + endpoint, "event_type=", "event_type=a&event_type=b", "event_type=order.*"} {
		expectOrgStatus(t, f.call(ctx, "GET", path+"?"+q, owner.token, ""), 400, "invalid_input")
	}
	id := ids[0]
	url := path + "/" + id + "/replay"
	for _, body := range []string{"", "{}", "null", `{"generation":-1}`, `{"generation":0}`, `{"generation":1.5}`, `{"generation":"1"}`, `{"generation":1,"data":{}}`} {
		expectOrgStatus(t, f.call(ctx, "POST", url, owner.token, body), 400, "invalid_input")
	}
	const first = `{"generation":1}`
	expectOrgStatus(t, f.call(ctx, "POST", url, owner.token, `{"generation":2}`), 409, "replay_conflict")
	// 强制新代次插入失败，旧投递的状态、预算和历史 Outbox 均须保留。
	if _, err := f.pool.Exec(ctx, "ALTER TABLE outbox_events ADD CONSTRAINT no_replay CHECK (generation=1)"); err != nil {
		t.Fatal(err)
	}
	expectOrgStatus(t, f.call(ctx, "POST", url, owner.token, first), 500, "internal_error")
	var intact bool
	err = f.pool.QueryRow(ctx, `SELECT status='dead_letter' AND retry_count=5 AND generation=1 AND
        (SELECT count(*)=1 AND bool_and(status='closed') FROM outbox_events WHERE delivery_id=d.id)
        FROM event_deliveries d WHERE id=$1`, id).Scan(&intact)
	if err != nil || !intact {
		t.Fatalf("重放写入失败未整体回滚 %v", err)
	}
	if _, err := f.pool.Exec(ctx, "ALTER TABLE outbox_events DROP CONSTRAINT no_replay"); err != nil {
		t.Fatal(err)
	}
	results := f.competingPosts(ctx, [2]string{url, url}, owner.token, first)
	if results[0].Code == 409 {
		results[0], results[1] = results[1], results[0]
	}
	accepted := orgJSON[map[string]any](t, results[0], 202)
	if !reflect.DeepEqual(accepted, map[string]any{"id": id, "status": "pending", "generation": float64(2), "retry_count": float64(0)}) {
		t.Fatal("重放未返回新代次摘要")
	}
	expectOrgStatus(t, results[1], 409, "replay_conflict")
	for _, status := range []string{"pending", "processing", "retry_scheduled", "succeeded", "dead_letter"} {
		if _, err := f.pool.Exec(ctx, "UPDATE event_deliveries SET status=$2 WHERE id=$1", id, status); err != nil {
			t.Fatal(err)
		}
		body := `{"generation":2}`
		if status == "dead_letter" {
			body = first
		}
		expectOrgStatus(t, f.call(ctx, "POST", url, owner.token, body), 409, "replay_conflict")
	}
	var tasks int
	if err := f.pool.QueryRow(ctx, "SELECT count(*) FROM outbox_events WHERE delivery_id=$1", id).Scan(&tasks); err != nil || tasks != 2 {
		t.Fatalf("并发重放生成了额外任务 %v", err)
	}
}

// TestDeliveryReplay 经真实队列和本地 HTTP 服务验证重放后立即成功，以及重新使用全部重试预算后成功。
func TestDeliveryReplay(t *testing.T) {
	for _, successAt := range []int32{3, 4} {
		// 每个场景使用独立的 PostgreSQL 和 Redis，首次投递和一次业务重试均返回 503。
		t.Run(fmt.Sprintf("successAt%d", successAt), func(t *testing.T) {
			c := newConsumerFixture(t)
			c.replayWebhook(t, successAt)
		})
	}
}

// replayWebhook 按代次推进真实投递，检查快照、签名、脱敏摘要和不可变历史。
func (c consumerFixture) replayWebhook(t *testing.T, successAt int32) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	const target = "http://93.184.216.34/original"
	c.webhookTarget(ctx, t, target)
	event := eventResponse(t, c.withIdempotencyKey("replay").call(ctx, "POST", c.base+"/events", c.owner.token,
		`{"event_type":"order.paid","data":{"order_id":9007199254740993,"amount":199}}`), 202)
	task := c.initialOutbox(ctx, t, event)[0]
	var id, secret string
	if err := c.pool.QueryRow(ctx, "SELECT id::text, signing_secret_id::text FROM event_deliveries WHERE event_id=$1", event.ID).Scan(&id, &secret); err != nil {
		t.Fatal(err)
	}
	path := c.base + "/deliveries/" + id
	if rows := pageJSON[any](t, c.call(ctx, "GET", path+"/attempts", c.owner.token, ""), 0); rows == nil || len(rows) != 0 {
		t.Fatal("尚未执行应返回空数组")
	}
	var calls atomic.Int32
	// 真实 HTTP 仅发往本地接收端，每次读取原始字节独立验签，响应中的敏感内容不得返回给浏览器。
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		number := calls.Add(1)
		c.checkWebhookRequest(t, r, int(number))
		if r.Header.Get("X-Hooklane-Delivery-Id") != id || r.Header.Get("X-Hooklane-Event-Id") != event.ID || r.URL.Path != "/original" {
			t.Error("重放未保留原投递快照")
		}
		if number < successAt {
			w.WriteHeader(503)
			fmt.Fprint(w, "private-response")
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer receiver.Close()
	policy := eventdeliveries.RetryPolicy{Enabled: true, MaxRetries: 1, BaseDelay: 50 * time.Millisecond, MaxDelay: 50 * time.Millisecond}
	for n := 1; n <= int(successAt); n++ {
		switch n {
		case 1:
			// 直接使用事件事务创建的首代任务。
		case 3:
			c.webhookTarget(ctx, t, "http://93.184.216.34/changed")
			expectOrgStatus(t, c.call(ctx, "POST", path+"/replay", c.owner.token, `{"generation":2}`), 202, "")
			var reset bool
			err := c.pool.QueryRow(ctx, `SELECT o.id::text, d.generation=3 AND d.retry_count=0 AND d.status='pending'
                AND d.next_retry_at IS NULL AND d.lock_token IS NULL AND d.locked_until IS NULL
                AND d.signing_secret_id=$2 AND d.target_url=$3 AND o.status='ready' AND d.xmin=o.xmin
                FROM event_deliveries d JOIN outbox_events o ON o.delivery_id=d.id AND o.generation=d.generation
                WHERE d.id=$1`, id, secret, target).Scan(&task, &reset)
			if err != nil || !reset {
				t.Fatalf("重放事务未创建完整的新代次或快照改变 %v", err)
			}
		default:
			task = c.awaitRetryOutbox(ctx, t, policy, id, n)
		}
		if count, err := c.relay.RunOnce(ctx); err != nil || count != 1 {
			t.Fatalf("发布第 %d 代任务失败 %v", n, err)
		}
		// 每次确认 Relay 已提交后再开始消费，避免接收方持锁检查受并行发布确认影响。
		if !t.Run(fmt.Sprintf("attempt%d", n), func(t *testing.T) {
			c.startConsumerWithPolicy(t, dispatcher.NewForTest(3*time.Second, 64, receiver.Listener.Addr().String()), policy)
			c.waitConsumerTask(ctx, t, task, asynq.TaskStateCompleted)
		}) {
			return
		}
		detail := orgJSON[map[string]any](t, c.call(ctx, "GET", path, c.owner.token, ""), 200)
		want := "retry_scheduled"
		if n == 2 {
			want = "dead_letter"
		} else if n == int(successAt) {
			want = "succeeded"
		}
		if detail["status"] != want || detail["generation"] != float64(n) || (detail["next_retry_at"] != nil) != (want == "retry_scheduled") ||
			calls.Load() != int32(n) {
			t.Fatalf("第 %d 代状态与排期不符，期望 %s", n, want)
		}
	}
	for offset := 0; offset < int(successAt); offset++ {
		rec := c.call(ctx, "GET", fmt.Sprintf("%s/attempts?limit=1&offset=%d", path, offset), c.owner.token, "")
		rows := pageJSON[map[string]any](t, rec, int(successAt))
		if len(rows) != 1 || len(rows[0]) != 11 || strings.Contains(rec.Body.String(), "private-response") {
			t.Fatal("时间线字段或响应脱敏错误")
		}
		a := rows[0]
		code, state, body := 503, "failed", "[redacted]"
		if offset == 0 {
			code, state, body = 200, "succeeded", "ok"
		}
		if a["delivery_id"] != id || a["attempt_number"] != float64(int(successAt)-offset) || a["generation"] != a["attempt_number"] ||
			a["status"] != state || a["http_status_code"] != float64(code) || a["response_body"] != body || a["completed_at"] == nil || a["duration_ms"] == nil {
			t.Fatalf("尝试分页第 %d 条未保留实际结果", offset+1)
		}
	}
	var complete bool
	err := c.pool.QueryRow(ctx, `SELECT count(*)=$2 AND bool_and(status='closed' AND publish_attempts=1)
        FROM outbox_events WHERE delivery_id=$1`, id, successAt).Scan(&complete)
	if err != nil || !complete {
		t.Fatalf("历史调度未完整保留 %v", err)
	}
}
