//go:build integration

package tests

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

// initialOutbox 校验每条投递恰有一个可立即发布的初始任务，返回有序任务 ID 供重放前后比较。
func (f orgFixture) initialOutbox(ctx context.Context, t *testing.T, event eventSummary) []string {
	t.Helper()
	var deliveries, ready int
	var ids []string
	// 以事件为起点保留零匹配场景。事务内的 now() 相同，能同时核对三张表的时间默认值。
	err := f.pool.QueryRow(ctx, `SELECT count(DISTINCT d.id),
		count(DISTINCT o.delivery_id) FILTER (
			WHERE d.status='pending' AND d.retry_count=0 AND o.generation=1 AND o.status='ready'
			AND d.generation=o.generation AND d.lock_token IS NULL AND d.locked_until IS NULL AND d.next_retry_at IS NULL
			AND o.publish_attempts=0 AND o.last_error IS NULL AND o.published_at IS NULL
			AND o.lock_token IS NULL AND o.locked_until IS NULL
			AND o.available_at=e.created_at AND o.created_at=e.created_at
			AND o.updated_at=e.created_at AND d.created_at=e.created_at),
		array_agg(o.id::text ORDER BY o.id) FILTER (WHERE o.id IS NOT NULL)
		FROM events e LEFT JOIN event_deliveries d ON d.event_id=e.id
		LEFT JOIN outbox_events o ON o.delivery_id=d.id
		WHERE e.id=$1 AND e.project_id=$2 AND e.matched_count=$3
		GROUP BY e.id`, event.ID, event.ProjectID, event.MatchedCount).Scan(&deliveries, &ready, &ids)
	if err != nil {
		t.Fatal(err)
	}
	if deliveries != event.MatchedCount || len(ids) != deliveries || ready != deliveries {
		t.Fatalf("匹配 %d 个订阅，实际投递 %d 条，任务 %d 条，初始状态正确的投递 %d 条",
			event.MatchedCount, deliveries, len(ids), ready)
	}
	return ids
}

// outboxRouting 验证三个订阅分别生成独立任务，使用同一幂等键重放时保留原任务。
func (f orgFixture) outboxRouting(t *testing.T) {
	ctx := t.Context()
	owner, org, project := f.endpointProject(ctx, t, "outbox-routing@example.com")
	base := projectBase(org, project)
	for i := range 3 {
		target := fmt.Sprintf(`{"name":"端点%d","target_url":"https://example.com/%d"}`, i, i)
		f.subscribedEndpoint(ctx, t, base, owner.token, target, allEvents)
	}
	sender := f.withIdempotencyKey("outbox-replay")
	event := eventResponse(t, sender.call(ctx, "POST", base+"/events", owner.token, paidEvent), 202)
	if event.MatchedCount != 3 {
		t.Fatalf("应匹配三个订阅，实际匹配 %d 个", event.MatchedCount)
	}
	before := f.initialOutbox(ctx, t, event)
	replay := eventResponse(t, sender.call(ctx, "POST", base+"/events", owner.token, paidEvent), 200)
	if replay != event || !slices.Equal(before, f.initialOutbox(ctx, t, replay)) {
		t.Fatal("幂等重放改变了事件或待发布任务")
	}
}

// skipLastOutbox 在临时数据库跳过第 501 行，模拟 SQL 成功但第二批实际写入数量不足。
func (f orgFixture) skipLastOutbox(ctx context.Context, t *testing.T, path, token string) {
	t.Helper()
	// 序列不随事务回滚，可在请求结束后确认故障确实发生在第 501 条任务。
	if _, err := f.pool.Exec(ctx, `CREATE SEQUENCE outbox_insert_number;
		CREATE FUNCTION skip_last_outbox() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF nextval('outbox_insert_number') = 501 THEN RETURN NULL; END IF;
			RETURN NEW;
		END; $$;
		CREATE TRIGGER skip_last_outbox BEFORE INSERT ON outbox_events
		FOR EACH ROW EXECUTE FUNCTION skip_last_outbox()`); err != nil {
		t.Fatal(err)
	}
	rec := f.call(ctx, "POST", path, token, paidEvent)
	var attempts int
	err := f.pool.QueryRow(ctx, "SELECT last_value FROM outbox_insert_number").Scan(&attempts)
	if _, dropErr := f.pool.Exec(ctx, `DROP TRIGGER skip_last_outbox ON outbox_events;
		DROP FUNCTION skip_last_outbox(); DROP SEQUENCE outbox_insert_number`); dropErr != nil {
		t.Fatal(dropErr)
	}
	if err != nil || attempts != 501 {
		t.Fatalf("未按预期写入第 501 条任务，实际尝试 %d 条，错误为 %v", attempts, err)
	}
	expectOrgStatus(t, rec, 500, "internal_error")
}
