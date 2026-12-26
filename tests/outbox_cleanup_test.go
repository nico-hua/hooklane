//go:build integration

package tests

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/outbox"
	"github.com/nico-hua/hooklane/internal/worker/cleanup"
)

// seedCleanupOutboxes 在独立测试库创建一次真实扇出，把投递和任务都置为八天前已成功结束。
// 同批任务的更新时间相同，返回的 ID 升序也是预期的清理顺序。
func (f orgFixture) seedCleanupOutboxes(ctx context.Context, t *testing.T, count int) []string {
	t.Helper()
	owner, org, project := f.endpointProject(ctx, t, "cleanup@example.com")
	base := projectBase(org, project)
	for i := range count {
		target := fmt.Sprintf(`{"name":"清理%d","target_url":"https://example.com/%d"}`, i, i)
		f.subscribedEndpoint(ctx, t, base, owner.token, target, allEvents)
	}
	event := eventResponse(t, f.withIdempotencyKey("cleanup").call(ctx, "POST", base+"/events", owner.token, paidEvent), 202)
	ids := f.initialOutbox(ctx, t, event)
	if len(ids) != count {
		t.Fatalf("应生成 %d 条任务，实际 %d", count, len(ids))
	}
	_, err := f.pool.Exec(ctx, `WITH completed AS (
		UPDATE event_deliveries SET status='succeeded', updated_at=now()-interval '8 days'
		WHERE event_id=$1 RETURNING id, updated_at
	) UPDATE outbox_events o SET status='closed', updated_at=d.updated_at
	FROM completed d WHERE o.delivery_id=d.id`, event.ID)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// cleanupOutboxIDs 读取隔离库中全部剩余任务，避免仅核对数量时遗漏误删。
func (f orgFixture) cleanupOutboxIDs(ctx context.Context, t *testing.T) []string {
	t.Helper()
	var ids []string
	if err := f.pool.QueryRow(ctx, "SELECT array_agg(id::text ORDER BY id) FROM outbox_events").Scan(&ids); err != nil {
		t.Fatal(err)
	}
	return ids
}

// newCleanupWorker 使用七天保留期和每批两条的上限，便于在小数据集上验证跨批次操作。
func (f orgFixture) newCleanupWorker(t *testing.T, dryRun bool, maxBatches int, m *metrics.Worker) *cleanup.Cleaner {
	t.Helper()
	cfg := cleanup.Config{DryRun: dryRun, Retention: 168 * time.Hour, Interval: time.Hour, BatchSize: 2, MaxBatches: maxBatches}
	s, err := cleanup.New(f.pool, cfg, slog.New(slog.DiscardHandler), m)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestOutboxCleanupEligibility 验证预览和删除使用相同的状态、更新时间和代次条件，并能分轮清完成功投递的所有历史。
func TestOutboxCleanupEligibility(t *testing.T) {
	f := newOrgFixture(t)
	ctx := t.Context()
	protected := []struct {
		task, delivery                     string
		taskDays, deliveryDays, generation int
	}{
		{"closed", "succeeded", 6, 8, 1},
		{"closed", "succeeded", 8, 6, 1},
		{"closed", "succeeded", 8, 8, 2},
		{"ready", "succeeded", 8, 8, 1},
		{"leased", "succeeded", 8, 8, 1},
		{"published", "succeeded", 8, 8, 1},
		{"closed", "pending", 8, 8, 1},
		{"closed", "processing", 8, 8, 1},
		{"closed", "retry_scheduled", 8, 8, 1},
		{"closed", "dead_letter", 8, 8, 1},
	}
	ids := f.seedCleanupOutboxes(ctx, t, len(protected)+1)
	for i, tc := range protected {
		_, err := f.pool.Exec(ctx, `WITH task AS (
			UPDATE outbox_events SET status=$2, updated_at=now()-$3::int*interval '1 day', generation=$4
			WHERE id=$1 RETURNING delivery_id
		) UPDATE event_deliveries d SET status=$5, updated_at=now()-$6::int*interval '1 day'
		FROM task WHERE d.id=task.delivery_id`, ids[i], tc.task, tc.taskDays, tc.generation, tc.delivery, tc.deliveryDays)
		if err != nil {
			t.Fatal(err)
		}
	}
	// 只有末条投递符合清理条件，它的两条历史任务和当前代都应纳入预览。
	_, err := f.pool.Exec(ctx, `WITH advanced AS (
		UPDATE event_deliveries d SET generation=3 FROM outbox_events o
		WHERE d.id=o.delivery_id AND o.id=$1 RETURNING d.id, d.updated_at, o.organisation_id
	) INSERT INTO outbox_events(delivery_id,organisation_id,generation,status,updated_at)
	SELECT id,organisation_id,g,'closed',updated_at FROM advanced CROSS JOIN generate_series(2,3) g`, ids[len(protected)])
	if err != nil {
		t.Fatal(err)
	}
	before := f.cleanupOutboxIDs(ctx, t)
	m := metrics.NewWorker()
	plan, err := f.newCleanupWorker(t, true, 1, m).RunOnce(ctx)
	if err != nil || plan.Candidates != 3 || plan.Deleted != 0 || plan.Batches != 0 ||
		!slices.Equal(before, f.cleanupOutboxIDs(ctx, t)) || metricValue(t, m.Gatherer(), "hooklane_outbox_cleanup_deleted_total") != 0 {
		t.Fatalf("预览应统计全部三条且不修改任务或删除计数，结果 %+v，错误 %v", plan, err)
	}
	s := f.newCleanupWorker(t, false, 1, m)
	for i, want := range []int64{2, 1, 0} {
		got, err := s.RunOnce(ctx)
		if err != nil || got.Deleted != want || got.Candidates != 0 || got.Batches != min(1, int(want)) {
			t.Fatalf("第 %d 轮应删除 %d 条，实际 %+v，错误 %v", i+1, want, got, err)
		}
	}
	if got := f.cleanupOutboxIDs(ctx, t); !slices.Equal(got, ids[:len(protected)]) {
		t.Fatalf("应只保留受保护任务 %v，实际 %v", ids[:len(protected)], got)
	}

	// 固定预览的数据库截止时间，避免机器时钟或运行耗时使相等条件漂移。
	if _, err := f.pool.Exec(ctx, `UPDATE outbox_events SET updated_at=$2 WHERE id=$1`, ids[0], plan.Cutoff); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE event_deliveries SET updated_at=$2
		WHERE id=(SELECT delivery_id FROM outbox_events WHERE id=$1)`, ids[1], plan.Cutoff); err != nil {
		t.Fatal(err)
	}
	for i, want := range []int64{0, 2} {
		cutoff := plan.Cutoff.Add(time.Duration(i) * time.Microsecond)
		if n, err := outbox.CountExpiredOutboxes(ctx, f.pool, cutoff); err != nil || n != want {
			t.Fatalf("截止 %s 应命中 %d 条，实际 %d，错误 %v", cutoff, want, n, err)
		}
		if n, err := outbox.DeleteExpiredOutboxes(ctx, f.pool, cutoff, 2); err != nil || n != want {
			t.Fatalf("截止 %s 应删除 %d 条，实际 %d，错误 %v", cutoff, want, n, err)
		}
	}
}

// TestOutboxCleanupFixedCutoff 让最后一条任务在批间达到保留期，验证本轮不会滚动推进数据库时间边界。
func TestOutboxCleanupFixedCutoff(t *testing.T) {
	f := newOrgFixture(t)
	ctx := t.Context()
	ids := f.seedCleanupOutboxes(ctx, t, 3)
	// 第一次删除后，剩余任务的更新时间落在本轮固定截止时间之后、第二批重新取时的截止时间之前。
	_, err := f.pool.Exec(ctx, `CREATE FUNCTION shift_remaining() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			UPDATE outbox_events SET updated_at=clock_timestamp()-interval '168 hours';
			RETURN NULL;
		END; $$;
		CREATE TRIGGER shift_remaining AFTER DELETE ON outbox_events
		FOR EACH STATEMENT EXECUTE FUNCTION shift_remaining()`)
	if err != nil {
		t.Fatal(err)
	}
	s := f.newCleanupWorker(t, false, 3, metrics.NewWorker())
	first, err := s.RunOnce(ctx)
	if err != nil || first.Deleted != 2 || !slices.Equal(f.cleanupOutboxIDs(ctx, t), ids[2:]) {
		t.Fatalf("本轮应保留刚达到保留期的任务，实际 %+v，错误 %v", first, err)
	}
	next, err := s.RunOnce(ctx)
	if err != nil || next.Deleted != 1 || !next.Cutoff.After(first.Cutoff) {
		t.Fatalf("下一轮应更新截止时间并清理剩余任务，实际 %+v，错误 %v", next, err)
	}
}

// TestOutboxCleanupConcurrent 持有最早任务的外部行锁，验证两个 Worker 跳过锁定行、按批次上限提交且没有重复计数。
func TestOutboxCleanupConcurrent(t *testing.T) {
	f := newOrgFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ids := f.seedCleanupOutboxes(ctx, t, 10)
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT id FROM outbox_events WHERE id=$1 FOR UPDATE", ids[0]); err != nil {
		t.Fatal(err)
	}
	workers := [2]*cleanup.Cleaner{
		f.newCleanupWorker(t, false, 2, metrics.NewWorker()),
		f.newCleanupWorker(t, false, 2, metrics.NewWorker()),
	}
	var results [2]cleanup.Result
	var errs [2]error
	var ready, wg sync.WaitGroup
	ready.Add(len(workers))
	for i, s := range workers {
		// 两个实例同时放行，各自写入独立槽位，主协程等全部退出后再核对提交结果。
		wg.Go(func() {
			ready.Done()
			ready.Wait()
			results[i], errs[i] = s.RunOnce(ctx)
		})
	}
	wg.Wait()
	for i, got := range results {
		if errs[i] != nil || got.Deleted != 4 || got.Batches != 2 {
			t.Fatalf("实例 %d 应提交两批共四条，实际 %+v，错误 %v", i, got, errs[i])
		}
	}
	if got := f.cleanupOutboxIDs(ctx, t); !slices.Equal(got, []string{ids[0], ids[9]}) {
		t.Fatalf("应保留锁定的首行 %s 和超出上限的末行 %s，实际 %v", ids[0], ids[9], got)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := outbox.DeleteExpiredOutboxes(ctx, f.pool, results[0].Cutoff, 2); err != nil || n != 2 {
		t.Fatalf("释放外部锁后应清完剩余两条任务，实际 %d，错误 %v", n, err)
	}
}

// TestOutboxCleanupShutdown 等待实际 SQL 被表锁阻塞后取消 Worker，验证在途清理可中断且不会叠加新一轮。
func TestOutboxCleanupShutdown(t *testing.T) {
	f := newOrgFixture(t)
	ctx := t.Context()
	ids := f.seedCleanupOutboxes(ctx, t, 2)
	blocker, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	if _, err := blocker.Exec(ctx, "LOCK TABLE outbox_events IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	m := metrics.NewWorker()
	s := f.newCleanupWorker(t, false, 2, m)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	// 由测试取消并等待清理退出，再释放外部锁检查数据。
	go func() {
		defer close(done)
		s.Run(runCtx)
	}()
	f.blockedBackend(ctx, t, int32(blocker.Conn().PgConn().PID()))
	if _, err := s.RunOnce(runCtx); err == nil {
		t.Fatal("同一实例允许重叠清理")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("停机后仍等待数据库锁")
	}
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.cleanupOutboxIDs(ctx, t), ids) || metricValue(t, m.Gatherer(), "hooklane_outbox_cleanup_errors_total") != 0 {
		t.Fatal("正常停机不应删除任务或累计故障")
	}
}

// TestOutboxCleanupCommitFailure 让第二批在提交时失败，检查进度和指标只累计已提交的第一批，下一轮能接续清理。
func TestOutboxCleanupCommitFailure(t *testing.T) {
	f := newOrgFixture(t)
	ctx := t.Context()
	ids := f.seedCleanupOutboxes(ctx, t, 5)
	// 让 ID 最大的任务最早过期，第一批应先删它和同龄任务中 ID 最小的一条。
	if _, err := f.pool.Exec(ctx, `UPDATE outbox_events SET updated_at=updated_at-interval '1 day' WHERE id=$1`, ids[4]); err != nil {
		t.Fatal(err)
	}
	// 延迟触发器在 DELETE 返回行数后才执行。序列独立于事务，重试时不会重复注入故障。
	_, err := f.pool.Exec(ctx, `CREATE SEQUENCE cleanup_deletes;
		CREATE FUNCTION fail_cleanup_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF nextval('cleanup_deletes')=3 THEN RAISE EXCEPTION '清理提交失败'; END IF;
			RETURN OLD;
		END; $$;
		CREATE CONSTRAINT TRIGGER fail_cleanup_commit AFTER DELETE ON outbox_events
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION fail_cleanup_commit()`)
	if err != nil {
		t.Fatal(err)
	}
	m := metrics.NewWorker()
	s := f.newCleanupWorker(t, false, 3, m)
	first, err := s.RunOnce(ctx)
	if err == nil || first.Batches != 1 || first.Deleted != 2 || !slices.Equal(f.cleanupOutboxIDs(ctx, t), ids[1:4]) {
		t.Fatalf("第二批失败后应只提交前两条，实际 %+v，错误 %v", first, err)
	}
	if deleted := metricValue(t, m.Gatherer(), "hooklane_outbox_cleanup_deleted_total"); deleted != 2 {
		t.Fatalf("失败批不应计入删除数量，实际 %v", deleted)
	}
	next, err := s.RunOnce(ctx)
	if err != nil || next.Batches != 2 || next.Deleted != 3 || len(f.cleanupOutboxIDs(ctx, t)) != 0 {
		t.Fatalf("故障恢复后应只提交剩余三条，实际 %+v，错误 %v", next, err)
	}
	for name, want := range map[string]float64{"deleted_total": 5, "errors_total": 1, "duration_seconds": 2} {
		if got := metricValue(t, m.Gatherer(), "hooklane_outbox_cleanup_"+name); got != want {
			t.Errorf("清理指标 %s 应为 %v，实际 %v", name, want, got)
		}
	}
}
