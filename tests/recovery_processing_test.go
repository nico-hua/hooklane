//go:build integration

package tests

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/outbox/repo"
)

// TestRecoveryProcessing 保留 Redis 中的旧消息，验证恢复只推进过期投递，新旧消息共存时只有新一代可以执行。
func TestRecoveryProcessing(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	q := repo.New(c.pool)
	service := eventdeliveries.NewService(c.pool)
	var rows [4]repo.ClaimOutboxEventsRow
	var leases [4]eventdeliveries.Lease
	for i, key := range []string{"leased", "ready", "published", "live"} {
		row, _ := c.enqueueLeased(ctx, t, key)
		lease, result, err := service.Claim(ctx, row.ID, row.DeliveryID, 1, time.Minute)
		if err != nil || result != eventdeliveries.Claimed {
			t.Fatalf("未取得首代执行租约，结果 %s，错误 %v", result, err)
		}
		rows[i], leases[i] = row, lease
	}
	// 消费者抢先领取后，发布者可能仍在确认、误判失败或已经确认成功。
	n, err := q.ReleaseOutboxEvent(ctx, repo.ReleaseOutboxEventParams{
		ID: rows[1].ID, LockToken: rows[1].LockToken, RetryDelay: pgtype.Interval{Valid: true},
	})
	if err != nil || n != 1 {
		t.Fatalf("未能将旧任务释放为 ready，错误 %v", err)
	}
	n, err = q.MarkOutboxPublished(ctx, repo.MarkOutboxPublishedParams{ID: rows[2].ID, LockToken: rows[2].LockToken})
	if err != nil || n != 1 {
		t.Fatalf("未能确认旧任务发布，错误 %v", err)
	}
	for i, row := range rows[:3] {
		tag, err := c.pool.Exec(ctx, `UPDATE event_deliveries SET locked_until=now(), next_retry_at=now()
			WHERE id=$1 AND status='processing' AND generation=1 AND lock_token=$2 AND locked_until>now()`,
			row.DeliveryID, leases[i].LockToken)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("未能使第 %d 条执行租约到期，错误 %v", i+1, err)
		}
	}
	c.processingRollback(ctx, t)
	c.processingContention(ctx, t, rows[0], rows[1])
	assertStaleLease(ctx, t, q, rows[0])

	var intact bool
	err = c.pool.QueryRow(ctx, `SELECT status='processing' AND generation=1 AND lock_token=$2 AND locked_until=$3
		FROM event_deliveries WHERE id=$1`, rows[3].DeliveryID, leases[3].LockToken, leases[3].LockedUntil).Scan(&intact)
	if err != nil || !intact {
		t.Fatalf("尚未过期的执行租约被改写，错误 %v", err)
	}
	c.processingReplay(ctx, t, rows[:])
}

// processingReplay 让消费者同时看到三条过期调度、一条有效租约的重复消息和三条新任务，只允许后三条到达执行器。
func (c consumerFixture) processingReplay(ctx context.Context, t *testing.T, rows []repo.ClaimOutboxEventsRow) {
	t.Helper()
	next := make(map[string]string)
	for _, row := range rows[:3] {
		c.expectNoDeliveryClaim(ctx, t, row.ID, row.DeliveryID, 1, eventdeliveries.Stale)
		var id string
		err := c.pool.QueryRow(ctx, `SELECT fresh.id::text FROM event_deliveries d
			JOIN outbox_events old ON old.delivery_id=d.id AND old.generation=1
			JOIN outbox_events fresh ON fresh.delivery_id=d.id AND fresh.generation=d.generation
			WHERE d.id=$1 AND d.status='pending' AND d.generation=2
			AND d.lock_token IS NULL AND d.locked_until IS NULL AND d.next_retry_at IS NULL
			AND old.id=$2 AND old.status='closed' AND old.lock_token IS NULL AND old.locked_until IS NULL
			AND fresh.id<>old.id AND fresh.status='ready' AND fresh.available_at<=now()
			AND fresh.publish_attempts=0 AND fresh.published_at IS NULL
			AND fresh.lock_token IS NULL AND fresh.locked_until IS NULL`, row.DeliveryID, row.ID).Scan(&id)
		if err != nil {
			t.Fatalf("投递 %s 未正确关闭旧任务并生成第二代，错误 %v", row.DeliveryID, err)
		}
		next[row.DeliveryID.String()] = id
	}
	if count, err := c.relay.RunOnce(ctx); err != nil || count != len(next) {
		t.Fatalf("应重新发布三条新代次任务，实际 %d，错误 %v", count, err)
	}
	for _, id := range next {
		c.waitConsumerTask(ctx, t, id, asynq.TaskStatePending)
	}
	_, probe, resume := c.startConsumer(t, c.pool, 15*time.Second)
	resume()
	for _, row := range rows {
		c.waitConsumerTask(ctx, t, row.ID.String(), asynq.TaskStateCompleted)
	}
	for _, id := range next {
		c.waitConsumerTask(ctx, t, id, asynq.TaskStateCompleted)
	}
	if probe.finished.Load() != 3 || len(probe.started) != 3 {
		t.Fatalf("只有三个新代次应进入执行器，实际完成 %d 次", probe.finished.Load())
	}
	for range 3 {
		lease := probe.next(ctx, t)
		if next[lease.Delivery.ID] == "" || lease.Generation != 2 || !lease.LockToken.Valid {
			t.Fatalf("执行器收到错误或重复的投递 %s，代次 %d", lease.Delivery.ID, lease.Generation)
		}
		delete(next, lease.Delivery.ID)
	}
}

// processingRollback 在最后一步阻止新 Outbox 插入，检查投递与旧任务的行版本均未改变。
func (c consumerFixture) processingRollback(ctx context.Context, t *testing.T) {
	t.Helper()
	if _, err := c.pool.Exec(ctx, "ALTER TABLE outbox_events ADD CONSTRAINT only_first CHECK (generation=1)"); err != nil {
		t.Fatal(err)
	}
	const versions = `SELECT string_agg(d.xmin::text || '/' || o.xmin::text, ',' ORDER BY o.id)
		FROM event_deliveries d JOIN outbox_events o ON o.delivery_id=d.id`
	var before, after string
	if err := c.pool.QueryRow(ctx, versions).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if n, err := c.newRecovery(t, 3).RecoverProcessing(ctx); err == nil || n != 0 {
		t.Fatalf("新 Outbox 写入失败时应回滚，实际恢复 %d 条，错误 %v", n, err)
	}
	if err := c.pool.QueryRow(ctx, versions).Scan(&after); err != nil || before != after {
		t.Fatalf("插入失败后投递或历史任务发生了变化，错误 %v", err)
	}
	if _, err := c.pool.Exec(ctx, "ALTER TABLE outbox_events DROP CONSTRAINT only_first"); err != nil {
		t.Fatal(err)
	}
}

// processingContention 分别锁住一条投递和另一条发布记录，解锁后让两个实例竞争剩余的过期租约。
func (c consumerFixture) processingContention(ctx context.Context, t *testing.T, first, second repo.ClaimOutboxEventsRow) {
	t.Helper()
	blocker, err := c.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	if _, err := blocker.Exec(ctx, "SELECT id FROM event_deliveries WHERE id=$1 FOR UPDATE", first.DeliveryID); err != nil {
		t.Fatal(err)
	}
	if _, err := blocker.Exec(ctx, "SELECT id FROM outbox_events WHERE id=$1 FOR UPDATE", second.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := c.newRecovery(t, 3).RecoverProcessing(ctx); err != nil || n != 1 {
		t.Fatalf("应跳过两条持锁记录，只恢复未被锁定的第三条，实际 %d，错误 %v", n, err)
	}
	if err := blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var counts [2]int
	var errs [2]error
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range counts {
		instance := c.newRecovery(t, 3)
		// 两个实例同时开始扫描，分别写入各自的结果槽位。
		wg.Go(func() {
			<-start
			counts[i], errs[i] = instance.RecoverProcessing(ctx)
		})
	}
	close(start)
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || counts[0]+counts[1] != 2 {
		t.Fatalf("两个实例合计应只恢复剩下的两条，实际 %v，错误 %v", counts, errs)
	}
}
