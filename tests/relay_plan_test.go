//go:build integration && experiment

package tests

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/outbox/repo"
)

// claimPlan 记录 sqlc 传给 pgx 的领取语句及实参，使两版实验都使用当时的生产 SQL。
type claimPlan struct {
	pgx.Tx
	query string
	args  []any
}

// Query 在空表上执行一次领取并保留原始调用，后续将同一语句交给 EXPLAIN ANALYZE。
func (p *claimPlan) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	p.query, p.args = query, args
	return p.Tx.Query(ctx, query, args...)
}

// TestRelayPlan 隔离比较五万条任务全部到期或全部在未来时的实际扫描量。测试结束后回滚临时数据。
func TestRelayPlan(t *testing.T) {
	f := newOrgFixture(t)
	ctx := t.Context()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// 复制当前版本的真实索引。使用临时表合成任务，避免为执行计划创建五万条无关的业务记录。
	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE outbox_events (LIKE public.outbox_events INCLUDING ALL) ON COMMIT DROP`); err != nil {
		t.Fatal(err)
	}
	plan := &claimPlan{Tx: tx}
	if _, err := repo.New(plan).ClaimOutboxEvents(ctx, repo.ClaimOutboxEventsParams{
		BatchSize: 5, LeaseDuration: pgtype.Interval{Valid: true, Microseconds: time.Minute.Microseconds()},
	}); err != nil {
		t.Fatal(err)
	}
	var scoped bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_attribute
		WHERE attrelid='outbox_events'::regclass AND attname='organisation_id')`).Scan(&scoped); err != nil {
		t.Fatal(err)
	}
	columns, values := "delivery_id,available_at", "gen_random_uuid(), statement_timestamp() + $1::interval"
	if scoped {
		columns += ",organisation_id"
		values += ",CASE WHEN n<=49990 THEN '00000000-0000-0000-0000-000000000001'::uuid ELSE '00000000-0000-0000-0000-000000000002'::uuid END"
	}
	for _, offset := range []string{"-1 hour", "1 hour"} {
		if _, err := tx.Exec(ctx, "TRUNCATE pg_temp.outbox_events"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "INSERT INTO pg_temp.outbox_events ("+columns+") SELECT "+values+" FROM generate_series(1,50000) AS s(n)", offset); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "ANALYZE pg_temp.outbox_events"); err != nil {
			t.Fatal(err)
		}
		t.Logf("50000 行，批次 5，到期偏移 %s", offset)
		rows, err := tx.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+plan.query, plan.args...)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range lines {
			t.Log(line)
		}
	}
}
