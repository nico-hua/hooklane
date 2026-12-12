//go:build integration

package tests

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/outbox/repo"
)

// TestRelayLeases 让两个领取事务同时持锁，检查跳过已锁行、到期顺序和崩溃后的租约接管。
func TestRelayLeases(t *testing.T) {
	f := newOrgFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	owner, org, project := f.endpointProject(ctx, t, "lease@example.com")
	base := projectBase(org, project)
	for i := range 6 {
		target := fmt.Sprintf(`{"name":"租约%d","target_url":"https://example.com/%d"}`, i, i)
		f.subscribedEndpoint(ctx, t, base, owner.token, target, allEvents)
	}
	event := eventResponse(t, f.withIdempotencyKey("lease").call(ctx, "POST", base+"/events", owner.token, paidEvent), 202)
	ids := f.initialOutbox(ctx, t, event)
	if len(ids) != 6 {
		t.Fatalf("预期六条任务，实际 %d", len(ids))
	}
	// 同一事件的初始任务具有相同的 available_at，按 ID 排序后锁住首行，延后末行。
	if _, err := f.pool.Exec(ctx, "UPDATE outbox_events SET available_at=now()+interval '1 hour' WHERE id=$1", ids[5]); err != nil {
		t.Fatal(err)
	}
	blocker, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	if _, err := blocker.Exec(ctx, "SELECT id FROM outbox_events WHERE id=$1 FOR UPDATE", ids[0]); err != nil {
		t.Fatal(err)
	}

	params := repo.ClaimOutboxEventsParams{
		BatchSize: 2, LeaseDuration: pgtype.Interval{Microseconds: time.Minute.Microseconds(), Valid: true},
	}
	var claimers [2]pgx.Tx
	for i := range claimers {
		tx, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		claimers[i] = tx
	}
	var batches [2][]repo.ClaimOutboxEventsRow
	var errs [2]error
	var wg sync.WaitGroup
	for i, tx := range claimers {
		// 两个领取者都返回后再提交，确保先取得的行锁对另一实例始终可见。
		wg.Go(func() {
			batches[i], errs[i] = repo.New(tx).ClaimOutboxEvents(ctx, params)
		})
	}
	wg.Wait()
	claimed := make(map[string]repo.ClaimOutboxEventsRow)
	for i, batch := range batches {
		if errs[i] != nil || len(batch) != 2 || batch[0].ID.String() >= batch[1].ID.String() {
			t.Fatalf("领取者 %d 未按 ID 顺序获得两条任务，实际 %d，错误 %v", i, len(batch), errs[i])
		}
		for _, row := range batch {
			if !row.LockToken.Valid || row.PublishAttempts != 1 {
				t.Fatalf("任务 %s 首次领取的令牌或尝试次数不正确", row.ID)
			}
			claimed[row.ID.String()] = row
		}
		if err := claimers[i].Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range ids[1:5] {
		if _, ok := claimed[id]; !ok {
			t.Fatalf("并发领取重复或遗漏了可领取任务 %s", id)
		}
	}
	q := repo.New(f.pool)
	if rows, err := q.ClaimOutboxEvents(ctx, params); err != nil || len(rows) != 0 {
		t.Fatalf("不应领取行锁未释放、租约有效或尚未到期的任务，实际 %d，错误 %v", len(rows), err)
	}
	if err := blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// 让其中一个发布者宕机，租约先于刚解锁的 ready 任务到期，直接推进数据库时间条件。
	old := claimed[ids[1]]
	tag, err := f.pool.Exec(ctx, `UPDATE outbox_events SET locked_until=available_at-interval '1 second'
		WHERE id=$1 AND lock_token=$2 AND status='leased' AND locked_until>now()`, old.ID, old.LockToken)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("未能提前结束有效租约，错误 %v", err)
	}
	assertStaleLease(ctx, t, q, old)
	rows, err := q.ClaimOutboxEvents(ctx, params)
	if err != nil || len(rows) != 2 || rows[0].ID != old.ID || rows[1].ID.String() != ids[0] {
		t.Fatalf("应依次领取过期任务和已解锁任务，实际 %v，错误 %v", rows, err)
	}
	current := rows[0]
	if !current.LockToken.Valid || current.LockToken == old.LockToken || current.PublishAttempts != 2 || rows[1].PublishAttempts != 1 {
		t.Fatal("接管任务应换发令牌且只增加对应任务的尝试次数")
	}
	assertStaleLease(ctx, t, q, old)
	n, err := q.MarkOutboxPublished(ctx, repo.MarkOutboxPublishedParams{ID: current.ID, LockToken: current.LockToken})
	if err != nil || n != 1 {
		t.Fatalf("接管者应能正常确认发布，实际更新 %d 条，错误 %v", n, err)
	}
}

// assertStaleLease 验证租约刚过期和另一实例接管后，旧持有者的成功与失败回写都不能改变状态。
func assertStaleLease(ctx context.Context, t *testing.T, q *repo.Queries, old repo.ClaimOutboxEventsRow) {
	t.Helper()
	n, err := q.MarkOutboxPublished(ctx, repo.MarkOutboxPublishedParams{ID: old.ID, LockToken: old.LockToken})
	if err != nil || n != 0 {
		t.Fatalf("旧租约不能确认发布，实际更新 %d 条，错误 %v", n, err)
	}
	n, err = q.ReleaseOutboxEvent(ctx, repo.ReleaseOutboxEventParams{
		ID: old.ID, LockToken: old.LockToken, RetryDelay: pgtype.Interval{Microseconds: time.Second.Microseconds(), Valid: true},
		LastError: pgtype.Text{String: "旧发布失败", Valid: true},
	})
	if err != nil || n != 0 {
		t.Fatalf("旧租约不能延迟重试，实际更新 %d 条，错误 %v", n, err)
	}
}
