//go:build integration

package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5"
	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/worker/producer"
	"github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// newRelayRedis 为发布测试启动独立 Redis，测试结束时先关闭管理连接再销毁容器。
func newRelayRedis(t *testing.T) *redis.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image: "redis:8.2.13-bookworm", ExposedPorts: []string{"6379/tcp"},
			WaitingFor: wait.ForLog("Ready to accept connections"),
		},
		Started: true,
	})
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatal(err)
	}
	addr, err := container.Endpoint(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	// Inspector 借用这个连接池，统一由测试关闭。
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	return client
}

// TestRelayPublication 验证两种事件入口都能在故障恢复后生成正确的 Asynq 任务，且不会提前消费。
func TestRelayPublication(t *testing.T) {
	f := newOrgFixture(t)
	admin := newRelayRedis(t)
	inspector := asynq.NewInspectorFromRedisClient(admin)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cfg := producer.Config{
		PollInterval: time.Second, BatchSize: 3, PublishConcurrency: 3,
		QueueHighWatermark: 200, QueueLowWatermark: 100,
		LeaseDuration: 30 * time.Second, PublishTimeout: 3 * time.Second,
	}
	client := producer.NewClient(queue.Config{Addr: admin.Options().Addr}, cfg.PublishTimeout)
	// 发布客户端独立于管理连接，由测试在 Redis 容器销毁前关闭。
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	relay, err := producer.NewRelay(f.pool, client, cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	owner, org, project := f.endpointProject(ctx, t, "relay@example.com")
	base := projectBase(org, project)
	for i := range 3 {
		target := fmt.Sprintf(`{"name":"端点%d","target_url":"https://example.com/%d"}`, i, i)
		f.subscribedEndpoint(ctx, t, base, owner.token, target, allEvents)
	}

	// 临时禁止 Redis 写入，验证 API 不依赖队列，并用同一个 Relay 和连接池重试。
	m := metrics.NewWorker()
	relay.WithMetrics(m)
	if err := admin.Do(ctx, "ACL", "SETUSER", "default", "-@write", "-@scripting").Err(); err != nil {
		t.Fatal(err)
	}
	event := eventResponse(t, f.withIdempotencyKey("relay-jwt").call(ctx, "POST", base+"/events", owner.token, paidEvent), 202)
	if len(f.initialOutbox(ctx, t, event)) != 3 {
		t.Fatal("JWT 提交应产生三条初始任务")
	}
	if _, err := relay.RunOnce(ctx); err == nil {
		t.Fatal("Redis 拒绝写入时发布应失败")
	}
	if err := admin.Do(ctx, "ACL", "SETUSER", "default", "+@write", "+@scripting").Err(); err != nil {
		t.Fatal(err)
	}
	if metricValue(t, m.Gatherer(), "hooklane_outbox_publish_total", "result", "failure") != 3 {
		t.Fatal("未统计实际释放的失败发布")
	}
	// 仅提前符合预期的重试时间，避免依赖固定等待或轮询时序。
	tag, err := f.pool.Exec(ctx, `UPDATE outbox_events SET available_at=now()
		WHERE status='ready' AND available_at>updated_at AND publish_attempts=1
		AND lock_token IS NULL AND locked_until IS NULL AND published_at IS NULL AND last_error<>''`)
	if err != nil || tag.RowsAffected() != 3 {
		t.Fatalf("Redis 不可写时三条任务应释放租约并延迟重试，实际 %d，错误 %v", tag.RowsAffected(), err)
	}
	if n, err := relay.RunOnce(ctx); err != nil || n != 3 {
		t.Fatalf("Redis 恢复后应发布三条任务，实际 %d，错误 %v", n, err)
	}
	f.verifyRelayTasks(ctx, t, inspector, 3)

	// 仅拒绝新的 published 回写，模拟 Redis 已成功入队但 PostgreSQL 尚未确认。
	_, token := f.issueKey(ctx, t, base, owner, newAPIKey)
	event = eventResponse(t, f.withIdempotencyKey("relay-key").call(ctx, "POST", externalEvents, token, paidEvent), 202)
	if len(f.initialOutbox(ctx, t, event)) != 3 {
		t.Fatal("API Key 提交应产生三条初始任务")
	}
	if _, err := f.pool.Exec(ctx, `ALTER TABLE outbox_events ADD CONSTRAINT reject_confirmation
		CHECK (status<>'published') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	if _, err := relay.RunOnce(ctx); err == nil {
		t.Fatal("数据库拒绝确认时应报告错误")
	}
	if metricValue(t, m.Gatherer(), "hooklane_outbox_publish_total", "result", "success") != 3 {
		t.Fatal("发布确认回滚不应计入成功")
	}
	info, err := inspector.GetQueueInfo("delivery")
	if err != nil || info.Pending != 6 {
		t.Fatalf("数据库确认失败时 Redis 应已有六条待消费任务，队列 %v，错误 %v", info, err)
	}
	if _, err := f.pool.Exec(ctx, "ALTER TABLE outbox_events DROP CONSTRAINT reject_confirmation"); err != nil {
		t.Fatal(err)
	}
	tag, err = f.pool.Exec(ctx, `UPDATE outbox_events SET locked_until=now()
		WHERE status='leased' AND lock_token IS NOT NULL AND locked_until IS NOT NULL
		AND publish_attempts=1 AND published_at IS NULL`)
	if err != nil || tag.RowsAffected() != 3 {
		t.Fatalf("未确认的三条任务应保留租约，实际 %d，错误 %v", tag.RowsAffected(), err)
	}
	if n, err := relay.RunOnce(ctx); err != nil || n != 3 {
		t.Fatalf("重新领取后应识别已入队的三条任务，实际 %d，错误 %v", n, err)
	}
	task := f.verifyRelayTasks(ctx, t, inspector, 6)
	task.Generation++
	if err := client.Enqueue(ctx, task); !errors.Is(err, producer.ErrTaskConflict) {
		t.Fatalf("同一任务 ID 对应不同调度代次时应报告冲突，实际 %v", err)
	}
}

// verifyRelayTasks 对照 PostgreSQL 已确认的任务逐条核实队列内容，返回一条任务供冲突测试使用。
func (f orgFixture) verifyRelayTasks(ctx context.Context, t *testing.T, inspector *asynq.Inspector, want int) queue.Task {
	t.Helper()
	info, err := inspector.GetQueueInfo("delivery")
	if err != nil || info.Size != want || info.Pending != want {
		t.Fatalf("队列应仅含 %d 条待消费任务，队列 %v，错误 %v", want, info, err)
	}
	rows, err := f.pool.Query(ctx, `SELECT o.id::text, o.delivery_id::text, o.generation
		FROM outbox_events o JOIN event_deliveries d ON d.id=o.delivery_id
		WHERE d.status='pending' AND o.status='published' AND o.generation=1 AND o.publish_attempts=2
		AND o.published_at IS NOT NULL AND o.lock_token IS NULL AND o.locked_until IS NULL AND o.last_error IS NULL`)
	if err != nil {
		t.Fatal(err)
	}
	expectedTasks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[queue.Task])
	if err != nil || len(expectedTasks) != want {
		t.Fatalf("应有 %d 条已发布任务且对应投递仍在等待，实际 %d，错误 %v", want, len(expectedTasks), err)
	}
	for _, expected := range expectedTasks {
		task, err := inspector.GetTaskInfo("delivery", expected.OutboxID)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if task.Queue != "delivery" || task.ID != expected.OutboxID || task.Type != "delivery:send:v1" || task.State != asynq.TaskStatePending ||
			json.Unmarshal(task.Payload, &payload) != nil || len(payload) != 3 ||
			payload["outbox_id"] != expected.OutboxID || payload["delivery_id"] != expected.DeliveryID ||
			payload["generation"] != float64(expected.Generation) {
			t.Fatalf("Outbox %s 对应的任务类型、状态或消息字段有误", expected.OutboxID)
		}
	}
	return expectedTasks[0]
}
