//go:build integration && experiment

package tests

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/outbox"
	"github.com/nico-hua/hooklane/internal/outbox/repo"
)

// cleanupPlan 对 sqlc 实际发出的删除语句执行计划分析，调用方必须回滚实验事务。
type cleanupPlan struct {
	pgx.Tx
	lines []string
}

// Exec 让 PostgreSQL 执行带真实参数的清理查询，保留计划、扫描行数和缓冲区统计。
func (p *cleanupPlan) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	rows, err := p.Tx.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+query, args...)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	p.lines, err = pgx.CollectRows(rows, pgx.RowTo[string])
	return rows.CommandTag(), err
}

// TestCleanupPlan 在同一个临时 PostgreSQL 容器对比有无部分索引的首批清理，两次均回滚。
func TestCleanupPlan(t *testing.T) {
	f := newOrgFixture(t)
	ctx := t.Context()
	f.seedCleanupOutboxes(ctx, t, 1)
	// 复用一个真实端点和订阅，扩充到五万条投递，其中四万条已成功且超过保留期。
	_, err := f.pool.Exec(ctx, `WITH seeded AS (
		INSERT INTO events (project_id, event_type, data, idempotency_key, request_hash)
		SELECT project_id, event_type, data, 'plan-'||n, request_hash FROM events CROSS JOIN generate_series(2,50000) n
		RETURNING id, idempotency_key
	), deliveries AS (
		INSERT INTO event_deliveries (event_id, endpoint_id, subscription_id, target_url, status, updated_at)
		SELECT s.id, d.endpoint_id, d.subscription_id, d.target_url,
			CASE WHEN split_part(s.idempotency_key,'-',2)::int <= 40000 THEN 'succeeded' ELSE 'pending' END,
			d.updated_at
		FROM seeded s CROSS JOIN event_deliveries d
		RETURNING id, status, updated_at
	)
	INSERT INTO outbox_events (delivery_id, status, updated_at, organisation_id)
	SELECT d.id, CASE WHEN d.status='succeeded' THEN 'closed' ELSE 'ready' END, d.updated_at, o.organisation_id
	FROM deliveries d CROSS JOIN outbox_events o`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, "ANALYZE outbox_events; ANALYZE event_deliveries"); err != nil {
		t.Fatal(err)
	}
	cutoff, err := outbox.CleanupCutoff(ctx, f.pool, 168*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := outbox.CountExpiredOutboxes(ctx, f.pool, cutoff); err != nil || n != 40000 {
		t.Fatalf("应有四万条候选，实际 %d，错误 %v", n, err)
	}
	for _, indexed := range []bool{false, true} {
		// 子测试事务同时回滚索引变化和 EXPLAIN ANALYZE 实际执行的删除。
		t.Run(map[bool]string{false: "without", true: "with"}[indexed], func(t *testing.T) {
			tx, err := f.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if !indexed {
				if _, err := tx.Exec(ctx, "DROP INDEX outbox_events_closed_idx"); err != nil {
					t.Fatal(err)
				}
			}
			plan := &cleanupPlan{Tx: tx}
			_, err = repo.New(plan).DeleteExpiredOutboxes(ctx, repo.DeleteExpiredOutboxesParams{
				Cutoff: pgtype.Timestamptz{Time: cutoff, Valid: true}, BatchSize: 500,
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range plan.lines {
				t.Log(line)
			}
			var remaining int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM outbox_events").Scan(&remaining); err != nil || remaining != 49500 {
				t.Fatalf("清理后应余 49500 条，实际 %d，错误 %v", remaining, err)
			}
		})
	}
}
