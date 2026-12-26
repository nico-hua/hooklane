//go:build integration

package tests

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/nico-hua/hooklane/internal/circuitbreaker"
	"github.com/nico-hua/hooklane/internal/concurrency"
	"github.com/nico-hua/hooklane/internal/dispatcher"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/outbox/repo"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/ratelimit"
	"github.com/nico-hua/hooklane/internal/worker/consumer"
	"github.com/nico-hua/hooklane/internal/worker/executor"
)

// TestWebhookDelivery 从生产事件路由经过真实数据库、Relay 和 Asynq 消费者，仅将最终网络连接定向到本地测试端点。
func TestWebhookDelivery(t *testing.T) {
	c := newConsumerFixture(t)
	// 真实网络策略仅在队列中只有回环地址任务时使用，后续用例一律注入本地连接。
	t.Run("blockedBeforePublishConfirmation", c.blockedWebhook)
	// 同一组真实请求分别覆盖自动排期与显式关闭时原有的终态策略。
	t.Run("http", func(t *testing.T) { c.webhookHTTP(t, true) })
	// 关闭新重试后网络超时和 429、5xx 仍应直接进入死信状态。
	t.Run("httpRetryDisabled", func(t *testing.T) { c.webhookHTTP(t, false) })

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	r := c.newRecovery(t, 50)
	if n, err := r.RecoverProcessing(ctx); err != nil || n != 0 {
		t.Fatalf("已保存的 HTTP 结果不应重新调度，恢复 %d 条，错误 %v", n, err)
	}
	if n, err := r.RecoverPending(ctx); err != nil || n != 0 {
		t.Fatalf("已关闭的投递不应重新发布，恢复 %d 条，错误 %v", n, err)
	}
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 0 {
		t.Fatalf("恢复后不应有待发布任务，实际 %d 条，错误 %v", n, err)
	}
}

// testSlots 为单独驱动执行器的测试连接隔离的 Redis，模拟与正式消费者一致的默认额度。
func (c consumerFixture) testSlots(t *testing.T) *concurrency.Limiter {
	t.Helper()
	return concurrency.New(testBucketClient(t, c.cfg.Addr), 5, 20*time.Second)
}

// startWebhookConsumer 复用正式的任务处理器与执行器，停机时先排空消费者再释放 HTTP 连接。
func (c consumerFixture) startWebhookConsumer(t *testing.T, d *dispatcher.Dispatcher) {
	t.Helper()
	c.startConsumerWithPolicy(t, d, eventdeliveries.DefaultRetryPolicy())
}

// startConsumerWithPolicy 为本轮消费装配指定的业务重试策略，队列重试策略保持不变。
func (c consumerFixture) startConsumerWithPolicy(t *testing.T, d *dispatcher.Dispatcher, policy eventdeliveries.RetryPolicy) {
	t.Helper()
	c.startProtectedConsumer(t, d, policy, circuitbreaker.Config{Window: time.Minute, MinRequests: 20, FailureThreshold: 50, OpenDuration: 30 * time.Second, ProbeLease: 20 * time.Second}, 5)
}

// startProtectedConsumer 为每个消费者共用同一个并发控制、限流和熔断连接池，测试端点仅允许拨号到隔离服务。
func (c consumerFixture) startProtectedConsumer(t *testing.T, d *dispatcher.Dispatcher, policy eventdeliveries.RetryPolicy, cfg circuitbreaker.Config, organisationMax int) {
	t.Helper()
	rdb := testBucketClient(t, c.cfg.Addr)
	t.Cleanup(d.CloseIdleConnections)
	service, err := eventdeliveries.NewServiceWithRetry(c.pool, policy, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	slots := concurrency.New(rdb, organisationMax, 20*time.Second)
	service = service.WithMetrics(c.workerMetrics)
	exec := executor.New(service, d, c.secrets, ratelimit.New(rdb), circuitbreaker.New(rdb, cfg).WithMetrics(c.workerMetrics), slots)
	handler, err := consumer.NewHandler(service, exec, 30*time.Second, 15*time.Second, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	server, err := consumer.NewServer(c.cfg, 2, 15*time.Second, handler.WithMetrics(c.workerMetrics))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Shutdown)
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
}

// webhookTarget 通过正式管理接口修改夹具中唯一的端点，已生成投递应保留各自的地址快照。
func (c consumerFixture) webhookTarget(ctx context.Context, t *testing.T, url string) {
	t.Helper()
	path := c.base + "/endpoints"
	rows := pageJSON[endpointView](t, c.call(ctx, "GET", path, c.owner.token, ""), 1)
	if len(rows) != 1 {
		t.Fatalf("夹具应只有一个端点，实际 %d 条", len(rows))
	}
	body := fmt.Sprintf(`{"target_url":%q}`, url)
	expectOrgStatus(t, c.call(ctx, "PATCH", path+"/"+rows[0].ID, c.owner.token, body), 200, "")
}

// webhookHTTP 在消费者启动前创建不同地址的投递，核对实际请求、响应分类、重试排期和同代幂等性。
func (c consumerFixture) webhookHTTP(t *testing.T, enabled bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	// 同一隔离数据库运行两种重试策略，各自核对本轮提交的指标。
	c.workerMetrics = metrics.NewWorker()
	var calls atomic.Int32
	// 只监听 httptest 的环回地址，超时场景通过请求取消信号结束。
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		c.checkWebhookRequest(t, r, 1)
		if r.URL.Path == "/timeout" {
			select {
			case <-r.Context().Done():
			case <-ctx.Done():
			}
			return
		}
		code, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/"))
		if err != nil {
			t.Error("快照地址被替换或跟随了重定向")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if code == http.StatusFound {
			w.Header().Set("Location", "/unexpected")
		}
		w.WriteHeader(code)
		if code != http.StatusNoContent {
			_, _ = w.Write([]byte(`{"token":"must-not-persist"}`))
		}
	}))
	t.Cleanup(endpoint.Close)

	cases := []struct {
		path, status, kind string
		code               int
	}{
		{"200", "succeeded", "", 200},
		{"201", "succeeded", "", 201},
		{"204", "succeeded", "", 204},
		{"302", "failed", "http_status", 302},
		{"400", "failed", "http_status", 400},
		{"408", "failed", "http_status", 408},
		{"429", "failed", "http_status", 429},
		{"500", "failed", "http_status", 500},
		{"timeout", "unknown", "timeout", 0},
	}
	ids := make([]string, len(cases))
	const target = "http://93.184.216.34/"
	for i, tc := range cases {
		c.webhookTarget(ctx, t, target+tc.path)
		const body = `{"event_type":"order.paid","data":{"order_id":9007199254740993,"amount":199}}`
		key := fmt.Sprintf("webhook-%t-%s", enabled, tc.path)
		event := eventResponse(t, c.withIdempotencyKey(key).call(ctx, "POST", c.base+"/events", c.owner.token, body), 202)
		tasks := c.initialOutbox(ctx, t, event)
		if len(tasks) != 1 {
			t.Fatalf("每个事件应产生一条投递，实际 %d 条", len(tasks))
		}
		ids[i] = tasks[0]
		if n, err := c.relay.RunOnce(ctx); err != nil || n != 1 {
			t.Fatalf("应发布一条投递，实际 %d 条，错误 %v", n, err)
		}
	}
	c.webhookTarget(ctx, t, target+"changed")
	policy := eventdeliveries.DefaultRetryPolicy()
	policy.Enabled = enabled
	c.startConsumerWithPolicy(t, dispatcher.NewForTest(2*time.Second, 64, endpoint.Listener.Addr().String()), policy)
	for i, tc := range cases {
		c.waitConsumerTask(ctx, t, ids[i], asynq.TaskStateCompleted)
		scheduled := enabled && (tc.code == 408 || tc.code == 429 || tc.code == 500 || tc.kind == "timeout")
		deliveryID := c.checkFirstAttempt(ctx, t, ids[i], tc.status, tc.kind, tc.code, scheduled)
		if i == 0 {
			// 成功确认后 Asynq 已释放任务 ID，再次发送同代任务仍须由数据库阻止重复投递。
			if err := c.client.Enqueue(ctx, queue.Task{OutboxID: ids[i], DeliveryID: deliveryID, Generation: 1}); err != nil {
				t.Fatal(err)
			}
			c.waitConsumerTask(ctx, t, ids[i], asynq.TaskStateCompleted)
			c.checkWebhookResult(ctx, t, ids[i], tc.status, tc.kind, tc.code)
		}
	}
	if n := calls.Load(); n != int32(len(cases)) {
		t.Fatalf("每次投递只应发送一次请求，实际收到 %d 次", n)
	}
	// 超时发生在对端已接收请求后，记为未知尝试。只有未安排再试的失败才进入死信。
	retries := 0.0
	if enabled {
		retries = 4
	}
	c.checkWorkerMetric(t, "delivery_duration_seconds", 9)
	c.checkWorkerMetric(t, "delivery_first_attempt_delay_seconds", 9)
	c.checkWorkerMetric(t, "delivery_attempts_total", 3, "result", "succeeded")
	c.checkWorkerMetric(t, "delivery_attempts_total", 5, "result", "failed")
	c.checkWorkerMetric(t, "delivery_attempts_total", 1, "result", "unknown")
	c.checkWorkerMetric(t, "deliveries_total", 3, "result", "succeeded")
	c.checkWorkerMetric(t, "deliveries_total", 6-retries, "result", "dead_letter")
	c.checkWorkerMetric(t, "dead_letters_total", 6-retries)
	c.checkWorkerMetric(t, "retries_total", retries)
	c.checkWorkerMetric(t, "worker_active", 0)
}

// checkWebhookRequest 在返回 HTTP 响应前检查数据库，证明尝试已提交且没有跨网络请求持有行锁。
func (c consumerFixture) checkWebhookRequest(t *testing.T, r *http.Request, attempt int) {
	t.Helper()
	var payload struct {
		ID        string    `json:"id"`
		EventType string    `json:"event_type"`
		CreatedAt time.Time `json:"created_at"`
		Data      struct {
			OrderID int64 `json:"order_id"`
			Amount  int   `json:"amount"`
		} `json:"data"`
	}
	body, readErr := io.ReadAll(r.Body)
	ts := r.Header.Get("X-Hooklane-Timestamp")
	sent, parseErr := strconv.ParseInt(ts, 10, 64)
	mac := hmac.New(sha256.New, c.signingKey)
	mac.Write([]byte(r.Header.Get("X-Hooklane-Delivery-Id") + "." + ts + "."))
	mac.Write(body)
	expected := "v1=" + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if readErr != nil || parseErr != nil || sent < time.Now().Unix()-300 || sent > time.Now().Unix()+300 ||
		!hmac.Equal([]byte(expected), []byte(r.Header.Get("X-Hooklane-Signature"))) {
		t.Error("接收方使用创建端点时取得的密钥验签失败")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&payload) != nil || payload.EventType != "order.paid" ||
		payload.Data.OrderID != 9007199254740993 || payload.Data.Amount != 199 {
		t.Error("请求体包含意外字段或原始事件数据、整数精度错误")
		return
	}
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || r.UserAgent() != "Hooklane/1.0" ||
		r.Header.Get("X-Hooklane-Event-Id") != payload.ID || r.Header.Get("X-Hooklane-Event-Type") != payload.EventType ||
		r.Header.Get("Authorization") != "" {
		t.Error("Webhook 请求方法或请求头不符合协议")
	}
	var processing bool
	err := c.pool.QueryRow(r.Context(), `SELECT d.status='processing' AND a.status='processing'
		AND a.attempt_number=$5 AND a.completed_at IS NULL AND o.status='published'
		FROM event_deliveries d JOIN events e ON e.id=d.event_id
		JOIN outbox_events o ON o.delivery_id=d.id AND o.generation=d.generation
		JOIN delivery_attempts a ON a.delivery_id=d.id AND a.generation=d.generation
		WHERE d.id=$1 AND e.id=$2 AND e.created_at=$3 AND d.target_url=$4
		FOR UPDATE OF d,o,a NOWAIT`, r.Header.Get("X-Hooklane-Delivery-Id"), payload.ID, payload.CreatedAt,
		"http://"+r.Host+r.URL.RequestURI(), attempt).Scan(&processing)
	if err != nil || !processing {
		t.Errorf("发送时应使用已提交且未持锁的投递快照和尝试，错误 %v", err)
	}
}

// checkWebhookResult 核实三表终态在同一事务中写入，响应摘要不应保存原始凭据。
func (c consumerFixture) checkWebhookResult(ctx context.Context, t *testing.T, id, status, kind string, code int) string {
	t.Helper()
	return c.checkFirstAttempt(ctx, t, id, status, kind, code, false)
}

// checkFirstAttempt 校验首次结果、数据库排期和关闭的 Outbox 同时提交，重试到期前不能提前换代。
func (c consumerFixture) checkFirstAttempt(ctx context.Context, t *testing.T, id, status, kind string, code int, scheduled bool) string {
	t.Helper()
	var deliveryID string
	var complete bool
	err := c.pool.QueryRow(ctx, `SELECT d.id::text,
		d.status=CASE WHEN a.status='succeeded' THEN 'succeeded' WHEN $5::boolean THEN 'retry_scheduled' ELSE 'dead_letter' END
		AND d.lock_token IS NULL AND d.locked_until IS NULL
		AND CASE WHEN $5::boolean THEN d.retry_count=1 AND d.next_retry_at IS NOT NULL
			AND d.next_retry_at BETWEEN a.completed_at + interval '5s' AND d.updated_at + interval '10s'
			ELSE d.retry_count=0 AND d.next_retry_at IS NULL END
		AND (SELECT count(*) FROM outbox_events WHERE delivery_id=d.id)=1
		AND o.status='closed' AND o.lock_token IS NULL AND o.locked_until IS NULL
		AND d.xmin=a.xmin AND d.xmin=o.xmin
		AND d.generation=1 AND a.attempt_number=1 AND a.status=$2
		AND a.completed_at>=a.started_at AND a.duration_ms>=0
		AND a.http_status_code IS NOT DISTINCT FROM NULLIF($3::int,0)
		AND a.error_message IS NOT DISTINCT FROM NULLIF($4::text,'')
		AND COALESCE(octet_length(a.response_body),0)<=64
		AND ($3::int IN (0,204) OR COALESCE(octet_length(a.response_body),0)>0)
		AND COALESCE(a.response_body,'') NOT LIKE '%must-not-persist%'
		AND (SELECT count(*) FROM delivery_attempts WHERE delivery_id=d.id)=1
		FROM outbox_events o JOIN event_deliveries d ON d.id=o.delivery_id AND d.generation=o.generation
		JOIN delivery_attempts a ON a.delivery_id=d.id AND a.generation=d.generation
		WHERE o.id=$1`, id, status, code, kind, scheduled).Scan(&deliveryID, &complete)
	if err != nil || !complete {
		t.Fatalf("投递 %s 的尝试、投递或任务终态错误，期望 %s / %d / %s，错误 %v", id, status, code, kind, err)
	}
	return deliveryID
}

// blockedWebhook 用生产网络策略拒绝本地地址，并验证先完成的消费者可阻止 Relay 迟到确认和重新发布。
func (c consumerFixture) blockedWebhook(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	// 即使策略回归也只会访问当前测试进程自己的临时端点。
	local := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("生产 Dispatcher 不允许访问本地地址")
	}))
	t.Cleanup(local.Close)
	c.webhookTarget(ctx, t, local.URL)
	row, task := c.enqueueLeased(ctx, t, "webhook-blocked")
	c.startWebhookConsumer(t, dispatcher.New(2*time.Second, 64))
	c.waitConsumerTask(ctx, t, task.OutboxID, asynq.TaskStateCompleted)
	assertStaleLease(ctx, t, repo.New(c.pool), row)
	c.checkWebhookResult(ctx, t, task.OutboxID, "failed", "blocked_target", 0)
	c.checkWorkerMetric(t, "delivery_duration_seconds", 0)
	c.checkWorkerMetric(t, "delivery_attempts_total", 1, "result", "failed")
	c.checkWorkerMetric(t, "dead_letters_total", 1)
}
