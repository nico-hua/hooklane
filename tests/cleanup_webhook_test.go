//go:build integration

package tests

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/nico-hua/hooklane/internal/delivery_attempts"
	"github.com/nico-hua/hooklane/internal/dispatcher"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/worker/cleanup"
)

// cleanupClosedGenerations 只在临时库中将指定投递及其已关闭的各代任务移到保留期外，核对实际删除量。
func (c consumerFixture) cleanupClosedGenerations(ctx context.Context, t *testing.T, deliveryID string, generations, deleted int64) {
	t.Helper()
	tag, err := c.pool.Exec(ctx, `WITH aged AS (
		UPDATE event_deliveries SET updated_at = now() - interval '8 days'
		WHERE id = $1 RETURNING id, updated_at
	)
	UPDATE outbox_events o SET updated_at = aged.updated_at
	FROM aged WHERE o.delivery_id = aged.id AND o.status = 'closed'`, deliveryID)
	if err != nil || tag.RowsAffected() != generations {
		t.Fatalf("应有 %d 代已关闭任务超过保留期，实际 %d 条，错误 %v", generations, tag.RowsAffected(), err)
	}
	s, err := cleanup.New(c.pool, cleanup.Config{
		DryRun: false, Retention: 168 * time.Hour, Interval: time.Hour, BatchSize: 500, MaxBatches: 20,
	}, slog.New(slog.DiscardHandler), c.workerMetrics)
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.RunOnce(ctx)
	if err != nil || result.Deleted != deleted {
		t.Fatalf("应删除 %d 条任务，实际 %d 条，错误 %v", deleted, result.Deleted, err)
	}
	var remaining int64
	err = c.pool.QueryRow(ctx, "SELECT count(*) FROM outbox_events WHERE delivery_id=$1", deliveryID).Scan(&remaining)
	if err != nil || remaining != generations-deleted {
		t.Fatalf("清理后应保留 %d 条任务，实际 %d 条，错误 %v", generations-deleted, remaining, err)
	}
}

// TestCleanupWebhook 删除成功投递的最后一代 Outbox 后，历史仍能查询，迟到的原任务不能再次发出 HTTP 请求。
func TestCleanupWebhook(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const target = "http://93.184.216.34/cleanup"
	c.webhookTarget(ctx, t, target)
	sender := c.withIdempotencyKey("cleanup-webhook")
	events := c.base + "/events"
	event := eventResponse(t, sender.call(ctx, "POST", events, c.owner.token, paidEvent), 202)
	ids := c.initialOutbox(ctx, t, event)
	if len(ids) != 1 {
		t.Fatalf("预期一条待发布任务，实际 %d 条", len(ids))
	}
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("应发布一条任务，实际 %d 条，错误 %v", n, err)
	}
	// 消费前从 Redis 取回原消息，待 Asynq 释放相同的任务 ID 后再次入队。
	info := c.waitConsumerTask(ctx, t, ids[0], asynq.TaskStatePending)
	task, err := queue.DecodeTask(info.Payload)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	// 仅在本地接收实际请求，同一接收端持续观察清理前后的发送次数。
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-Hooklane-Event-Id") != event.ID || r.Header.Get("X-Hooklane-Delivery-Id") != task.DeliveryID {
			t.Error("收到的请求与原事件或投递不符")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(receiver.Close)
	c.startWebhookConsumer(t, dispatcher.NewForTest(2*time.Second, 64, receiver.Listener.Addr().String()))
	c.waitConsumerTask(ctx, t, task.OutboxID, asynq.TaskStateCompleted)
	id := c.checkWebhookResult(ctx, t, task.OutboxID, "succeeded", "", http.StatusNoContent)
	c.cleanupClosedGenerations(ctx, t, id, 1, 1)

	// 原 Outbox 已不存在，领取时无法验证关联，消费者应直接归档迟到消息。
	if err := c.client.Enqueue(ctx, task); err != nil {
		t.Fatal(err)
	}
	late := c.waitConsumerTask(ctx, t, task.OutboxID, asynq.TaskStateArchived)
	if late.Retried != 0 || calls.Load() != 1 {
		t.Fatalf("迟到任务重试 %d 次，接收端共收到 %d 次请求", late.Retried, calls.Load())
	}
	if replay := eventResponse(t, sender.call(ctx, "POST", events, c.owner.token, paidEvent), 200); replay != event {
		t.Fatal("清理后幂等重放应返回原事件")
	}
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 0 {
		t.Fatalf("重复接入不应产生新任务，发布 %d 条，错误 %v", n, err)
	}
	got := orgJSON[eventSummary](t, c.call(ctx, "GET", events+"/"+event.ID, c.owner.token, ""), 200)
	if got != event {
		t.Fatal("清理后查询到的事件与原事件不符")
	}
	path := c.base + "/deliveries/" + id
	delivery := orgJSON[deliveryView](t, c.call(ctx, "GET", path, c.owner.token, ""), 200)
	if delivery.ID != id || delivery.EventID != event.ID || delivery.Status != "succeeded" || delivery.TargetURL != target {
		t.Fatal("清理后未保留投递的归属、成功状态或地址快照")
	}
	attempts := pageJSON[deliveryattempts.Attempt](t, c.call(ctx, "GET", path+"/attempts", c.owner.token, ""), 1)
	if len(attempts) != 1 || attempts[0].DeliveryID != id || attempts[0].Generation != task.Generation ||
		attempts[0].AttemptNumber != 1 || attempts[0].Status != "succeeded" || attempts[0].CompletedAt == nil ||
		attempts[0].HTTPStatusCode == nil || *attempts[0].HTTPStatusCode != http.StatusNoContent {
		t.Fatal("清理及重复消费后应仅保留原有的一次成功尝试")
	}
}
