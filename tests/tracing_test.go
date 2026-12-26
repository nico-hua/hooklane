//go:build integration

package tests

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/delivery_attempts"
	"github.com/nico-hua/hooklane/internal/dispatcher"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/tracing"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// recordTrace 顺序模拟两个独立进程，切换前须完成上一阶段工作，不能与其他全局提供者测试并行。
func recordTrace(t *testing.T, service string) *tracetest.SpanRecorder {
	t.Helper()
	prev := otel.GetTracerProvider()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder),
		sdktrace.WithResource(resource.NewSchemaless(attribute.String("service.name", service))))
	otel.SetTracerProvider(provider)
	// 先排空后注册的消费者，再恢复原提供者，避免影响后续测试。
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 2*time.Second)
		defer cancel()
		if err := provider.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	return recorder
}

// traceHeader 核对 W3C 父引用的完整字节，保留 SDK 生成随机 Trace ID 时设置的标志位。
func traceHeader(sc trace.SpanContext) string {
	return fmt.Sprintf("00-%s-%s-%02x", sc.TraceID(), sc.SpanID(), byte(sc.TraceFlags()))
}

// TestWebhookTrace 用真实的路由、数据库、Redis 和本地 HTTP 请求核对单事件双投递的父子关系与数据边界。
func TestWebhookTrace(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	api := recordTrace(t, "hooklane-api")
	c.webhookTarget(ctx, t, "http://93.184.216.34/private-path-a")
	c.subscribedEndpoint(ctx, t, c.base, c.owner.token,
		`{"name":"第二个端点","target_url":"http://93.184.216.34/private-path-b","rate_limit":10,"rate_limit_burst":10,"circuit_breaker_enabled":true}`, allEvents)
	_, key := c.issueKey(ctx, t, c.base, c.owner, newAPIKey)
	event := eventResponse(t, c.withIdempotencyKey("private-key-value").call(ctx, "POST", externalEvents, key,
		`{"event_type":"order.paid","data":{"order_id":"private-order-value"}}`), 202)
	ids := c.initialOutbox(ctx, t, event)
	if len(ids) != 2 {
		t.Fatal("一个事件应扇出到两个端点")
	}
	worker := recordTrace(t, "hooklane-worker")
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 2 {
		t.Fatalf("发布数量 %d，错误 %v", n, err)
	}
	for _, id := range ids {
		info := c.waitConsumerTask(ctx, t, id, asynq.TaskStatePending)
		if _, err := queue.DecodeTask(info.Payload); err != nil {
			t.Fatal("队列消息添加了协议外字段")
		}
	}

	// 实际拨号只到测试服务，验证内部追踪头没有随签名请求发给外部端点。
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, name := range []string{"Traceparent", "Tracestate", "Baggage", "Authorization"} {
			if r.Header.Values(name) != nil {
				t.Errorf("外发请求带有 %s", name)
			}
		}
		if r.Header.Get("X-Hooklane-Event-Id") != event.ID || !strings.HasPrefix(r.Header.Get("X-Hooklane-Signature"), "v1=") {
			t.Error("未收到对应事件的签名投递")
		}
		_, _ = w.Write([]byte("private-response-value"))
	}))
	t.Cleanup(receiver.Close)
	c.startWebhookConsumer(t, dispatcher.NewForTest(2*time.Second, 64, receiver.Listener.Addr().String()))
	for _, id := range ids {
		c.waitConsumerTask(ctx, t, id, asynq.TaskStateCompleted)
		c.checkWebhookResult(ctx, t, id, "succeeded", "", 200)
	}

	var root trace.SpanContext
	for _, s := range api.Ended() {
		if s.Name() == "outbox.create" {
			root = s.SpanContext()
		}
	}
	if !root.IsValid() {
		t.Fatal("缺少 Outbox 创建节点")
	}
	var match bool
	parent := traceHeader(root)
	err := c.pool.QueryRow(ctx, `SELECT count(*)=2 AND bool_and(traceparent IS NOT DISTINCT FROM $1)
        FROM outbox_events WHERE id::text=ANY($2::text[])`, parent, ids).Scan(&match)
	if err != nil || !match {
		t.Fatalf("同批 Outbox 未持久化共同父节点 %v", err)
	}

	counts := make(map[string]int)
	byParent := make(map[trace.SpanID]map[string]int)
	var spans []sdktrace.ReadOnlySpan
	for _, s := range append(api.Ended(), worker.Ended()...) {
		metadata := fmt.Sprint(s.Name(), s.Attributes(), s.Events(), s.Links(), s.Status())
		for _, private := range []string{c.owner.token, key, "whsec_", "v1=", "private-", "93.184.216.34"} {
			if strings.Contains(metadata, private) {
				t.Fatal("追踪数据泄露凭据、业务内容或投递地址")
			}
		}
		if s.SpanContext().TraceID() != root.TraceID() {
			continue
		}
		spans = append(spans, s)
		counts[s.Name()]++
		if s.SpanKind() == trace.SpanKindServer {
			counts["server"]++
		}
		pid := s.Parent().SpanID()
		if byParent[pid] == nil {
			byParent[pid] = make(map[string]int)
		}
		byParent[pid][s.Name()]++
	}
	for _, name := range []string{"server", "event.create", "event.idempotency", "subscription.match", "delivery.create", "outbox.create", "circuitbreaker.check", "ratelimit.check"} {
		if counts[name] != 1 {
			t.Fatalf("期望一个 %s 节点，实际 %d", name, counts[name])
		}
	}
	for _, name := range []string{"outbox.publish", "delivery.process"} {
		if byParent[root.SpanID()][name] != 2 {
			t.Fatalf("%s 应有两个独立分支", name)
		}
	}
	for _, s := range spans {
		children := byParent[s.SpanContext().SpanID()]
		switch s.Name() {
		case "outbox.publish":
			if children["asynq.enqueue"] != 1 {
				t.Fatal("每次发布应关联一次入队")
			}
		case "delivery.process":
			for _, child := range []string{"delivery.claim", "concurrency.acquire", "delivery.start", "http.dispatch", "delivery.finish"} {
				if children[child] != 1 {
					t.Fatalf("每条投递应包含独立的 %s 节点", child)
				}
			}
		}
	}
	if os.Getenv("HOOKLANE_TEST_TEMPO") == "1" {
		exportTestTrace(ctx, t, spans)
	}
}

// exportTestTrace 仅在主动选择本地演练时导出已核验的单条合成链路，默认测试不依赖 Tempo。
func exportTestTrace(ctx context.Context, t *testing.T, spans []sdktrace.ReadOnlySpan) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	exporter, err := tracing.NewExporter(ctx, "tempo:4317")
	if err != nil {
		t.Fatal(err)
	}
	sendErr := exporter.ExportSpans(ctx, spans)
	if err := exporter.Shutdown(ctx); err != nil {
		t.Error(err)
	}
	if sendErr != nil {
		t.Fatal(sendErr)
	}
	t.Logf("Tempo trace_id=%s spans=%d", spans[0].SpanContext().TraceID(), len(spans))
}

// TestTraceGenerations 复用一次投递依次完成自动重试、故障恢复、限流延期与手动重放，检查每代追踪引用。
func TestTraceGenerations(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	recorder := recordTrace(t, "hooklane-worker")
	const traceID = "cce9abe540864fd49d5d2d9848a301db"
	const state = "example=hooklane"
	router := c.router
	// 仅接入时附带上游追踪头，重放应由另一个独立的管理请求发起。
	c.router = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == c.base+"/events" {
			r.Header.Set("Traceparent", "00-"+traceID+"-acc7f710b651bb02-01")
			r.Header.Set("Tracestate", state)
		}
		router.ServeHTTP(w, r)
	})
	first, _ := c.failForRetry(ctx, t, "trace-generations")
	parent := first.TraceParent
	if !strings.HasPrefix(parent, "00-"+traceID+"-") || first.TraceState != state {
		t.Fatal("首次领取没有继承上游 Trace 和 Tracestate")
	}
	// 待重试投递仍需从已关闭的首代任务继承追踪引用。
	c.cleanupClosedGenerations(ctx, t, first.Delivery.ID, 1, 0)
	// 仅提前临时库中的到期时间，实际执行锁定、换代和发布。
	if _, err := c.pool.Exec(ctx, "UPDATE event_deliveries SET next_retry_at=clock_timestamp() WHERE status='retry_scheduled'"); err != nil {
		t.Fatal(err)
	}
	service := eventdeliveries.NewService(c.pool)
	if n, err := service.ScheduleRetries(ctx, 1); err != nil || n != 1 {
		t.Fatalf("重试换代失败 %d %v", n, err)
	}
	// 每次换代后均从数据库重新读取标识，由正式 Relay 和领取查询传递上下文。
	claim := func(generation int32) eventdeliveries.Lease {
		t.Helper()
		if n, err := c.relay.RunOnce(ctx); err != nil || n != 1 {
			t.Fatalf("发布第 %d 代失败 %v", generation, err)
		}
		var id, deliveryID pgtype.UUID
		if err := c.pool.QueryRow(ctx, "SELECT id,delivery_id FROM outbox_events WHERE generation=$1 AND status='published'", generation).Scan(&id, &deliveryID); err != nil {
			t.Fatal(err)
		}
		lease := c.claimAttemptLease(ctx, t, id, deliveryID, generation)
		if lease.TraceParent != parent || lease.TraceState != state || lease.Delivery.ID != first.Delivery.ID {
			t.Fatalf("第 %d 代领取丢失关联", generation)
		}
		return lease
	}
	c.expireAttemptLease(ctx, t, claim(2))
	recovery := c.newRecovery(t, 1)
	if n, err := recovery.RecoverProcessing(ctx); err != nil || n != 1 {
		t.Fatalf("恢复过期租约失败 %d %v", n, err)
	}
	third := claim(3)
	if err := service.DeferDelivery(tracing.Restore(ctx, third.TraceParent, third.TraceState), third, time.Second, eventdeliveries.RateLimited); err != nil {
		t.Fatal(err)
	}
	if _, err := c.pool.Exec(ctx, "UPDATE outbox_events SET available_at=clock_timestamp() WHERE generation=4"); err != nil {
		t.Fatal(err)
	}
	fourth := claim(4)
	item, started, err := service.StartExecution(ctx, fourth)
	if !started || err != nil {
		t.Fatalf("创建尝试失败 %v", err)
	}
	if saved, err := service.FinishExecution(ctx, fourth, item.AttemptID, deliveryattempts.Result{Status: "failed", HTTPStatusCode: 400, ErrorMessage: "http_status"}); err != nil || !saved {
		t.Fatalf("终态更新失败 %v", err)
	}
	// 死信的四代任务都应保留，手动重放仍能关联原链路。
	c.cleanupClosedGenerations(ctx, t, first.Delivery.ID, 4, 0)
	expectOrgStatus(t, c.call(ctx, "POST", c.base+"/deliveries/"+first.Delivery.ID+"/replay", c.owner.token, `{"generation":4}`), 202, "")
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("发布重放任务失败 %d %v", n, err)
	}
	c.agePublications(ctx, t, 1)
	var id string
	if err := c.pool.QueryRow(ctx, "SELECT id::text FROM outbox_events WHERE generation=5").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := c.inspector.DeleteTask(queue.QueueName, id); err != nil {
		t.Fatal(err)
	}
	if n, err := recovery.RecoverPending(ctx); err != nil || n != 1 {
		t.Fatalf("恢复丢失任务失败 %d %v", n, err)
	}
	claim(5)
	expected := map[string]int{"delivery.retry": 1, "delivery.recover": 2, "delivery.defer": 1, "delivery.replay": 1}
	for _, s := range recorder.Ended() {
		if _, ok := expected[s.Name()]; !ok {
			continue
		}
		expected[s.Name()]--
		if s.Name() == "delivery.replay" {
			links := s.Links()
			if s.SpanContext().TraceID().String() == traceID || len(links) != 1 || traceHeader(links[0].SpanContext) != parent {
				t.Fatal("手动重放未通过独立请求的 Span Link 关联原 Outbox")
			}
		} else if s.SpanContext().TraceID().String() != traceID {
			t.Fatalf("%s 未关联原始 Trace", s.Name())
		}
	}
	for name, n := range expected {
		if n != 0 {
			t.Fatalf("%s 计数差异 %d", name, n)
		}
	}
}

// TestTraceFallback 同批领取历史空引用、损坏引用和正常记录，验证追踪异常不阻碍领取也不串联其他事件。
func TestTraceFallback(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	prev := otel.GetTracerProvider()
	// 关闭追踪时仍可接入事件，产生的空引用与老版本记录等价。
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	otel.SetTracerProvider(noop.NewTracerProvider())
	old := c.createTask(ctx, t, "trace-off")
	invalid := c.createTask(ctx, t, "trace-invalid")
	var empty bool
	if err := c.pool.QueryRow(ctx, "SELECT traceparent IS NULL AND tracestate IS NULL FROM outbox_events WHERE id=$1", old).Scan(&empty); err != nil || !empty {
		t.Fatalf("关闭追踪后的引用应为空 %v", err)
	}
	if _, err := c.pool.Exec(ctx, "UPDATE outbox_events SET traceparent='bad',tracestate='invalid' WHERE id=$1", invalid); err != nil {
		t.Fatal(err)
	}
	recorder := recordTrace(t, "hooklane-worker")
	valid := c.createTask(ctx, t, "trace-valid")
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 3 {
		t.Fatalf("同批发布失败 %d %v", n, err)
	}
	_, probe, resume := c.startConsumer(t, c.pool, 10*time.Second)
	resume()
	for _, id := range []string{old, invalid, valid} {
		c.waitConsumerTask(ctx, t, id, asynq.TaskStateCompleted)
	}
	if probe.finished.Load() != 3 {
		t.Fatal("异常上下文阻碍了消费")
	}
	distinct := map[trace.TraceID]int{}
	for _, s := range recorder.Ended() {
		if s.Name() == "outbox.publish" || s.Name() == "delivery.process" {
			distinct[s.SpanContext().TraceID()]++
		}
	}
	// 仅正常记录的发布、消费共享同一条链路，其余四个操作均应成为独立根节点。
	if len(distinct) != 5 {
		t.Fatalf("预期五条独立链路，得到 %d", len(distinct))
	}
}
