//go:build integration

package tests

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// outboxBackfill 在独立命名空间重放升级脚本，验证历史投递的筛选、发布进度保留与调度代次约束。
func (f orgFixture) outboxBackfill(t *testing.T) {
	ctx := t.Context()
	script, err := os.ReadFile(filepath.Join("..", "sql", "schema", "outbox_events.sql"))
	if err != nil {
		t.Fatal(err)
	}
	// 单独建连以隔离 search_path，脚本自行提交事务，测试数据随临时数据库清理。
	conn, err := pgx.ConnectConfig(ctx, f.pool.Config().ConnConfig)
	if err != nil {
		t.Fatal("无法连接临时数据库")
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `CREATE SCHEMA outbox_history;
		SET search_path TO outbox_history;
		CREATE TABLE event_deliveries (LIKE public.event_deliveries INCLUDING ALL);
		INSERT INTO event_deliveries(event_id, endpoint_id, subscription_id, target_url, status)
		SELECT gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), 'https://example.com', state
		FROM unnest(ARRAY['pending','processing','retry_scheduled','succeeded','dead_letter']) AS t(state)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, string(script)); err != nil {
		t.Fatal(err)
	}
	// 将首代任务标为已发布，再运行脚本时必须跳过它，即使投递本身仍为 pending。
	var id, deliveryID string
	err = conn.QueryRow(ctx, `UPDATE outbox_events o SET status='published', published_at=now(), publish_attempts=2
		FROM event_deliveries d WHERE d.id=o.delivery_id AND d.status='pending'
		AND o.generation=1 AND o.status='ready' AND o.publish_attempts=0 AND o.available_at=o.created_at
		AND o.lock_token IS NULL AND o.locked_until IS NULL AND o.last_error IS NULL AND o.published_at IS NULL
		RETURNING o.id::text, d.id::text`).Scan(&id, &deliveryID)
	if err != nil {
		t.Fatalf("历史待投递记录未正确生成初始任务：%v", err)
	}
	if _, err := conn.Exec(ctx, string(script)); err != nil {
		t.Fatal(err)
	}
	var preserved bool
	err = conn.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(id=$1 AND delivery_id=$2 AND generation=1
		AND status='published' AND publish_attempts=2 AND published_at IS NOT NULL)
		FROM outbox_events`, id, deliveryID).Scan(&preserved)
	if err != nil || !preserved {
		t.Fatalf("重复回填应只保留原待投递记录的已发布任务：%v", err)
	}
	var indexed bool
	err = conn.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_indexes WHERE schemaname='outbox_history' AND tablename='outbox_events'
		AND indexname='outbox_events_published_idx'
		AND indexdef LIKE '%(published_at, id) WHERE %status%published%'
	)`).Scan(&indexed)
	if err != nil || !indexed {
		t.Fatalf("重复升级应保留按发布时间和 ID 扫描的部分索引，错误 %v", err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO outbox_events(delivery_id, generation) VALUES ($1, 2)`, deliveryID); err != nil {
		t.Fatalf("同一投递应允许其他调度代次：%v", err)
	}
	for _, tc := range []struct{ code, query string }{
		{"23505", `INSERT INTO outbox_events(delivery_id, generation) VALUES ($1, 1)`},
		{"23503", `UPDATE outbox_events SET delivery_id=gen_random_uuid() WHERE delivery_id=$1`},
		{"23514", `INSERT INTO outbox_events(delivery_id, generation) VALUES ($1, 0)`},
		{"23514", `INSERT INTO outbox_events(delivery_id, generation, publish_attempts) VALUES ($1, 3, -1)`},
		{"23514", `INSERT INTO outbox_events(delivery_id, generation, status) VALUES ($1, 3, 'pending')`},
	} {
		_, err := conn.Exec(ctx, tc.query, deliveryID)
		var dbErr *pgconn.PgError
		if !errors.As(err, &dbErr) || dbErr.Code != tc.code {
			t.Errorf("%s 期望 SQLSTATE %s，实际为 %v", tc.query, tc.code, err)
		}
	}
}
