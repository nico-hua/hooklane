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

// TestEndpointRateUpgrade 验证历史端点的限流、熔断和并发默认值，重复升级保留配置且拒绝非法值。
func TestEndpointRateUpgrade(t *testing.T) {
	f := newOrgFixture(t)
	ctx := t.Context()
	script, err := os.ReadFile(filepath.Join("..", "sql", "schema", "endpoint_rate_limits.sql"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := f.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `CREATE TEMP TABLE endpoints (id int); INSERT INTO endpoints VALUES (1),(2)`); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{string(script), "UPDATE endpoints SET rate_limit=20, rate_limit_burst=40 WHERE id=2", string(script)} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var intact bool
	if err := conn.QueryRow(ctx, `SELECT count(*)=2 AND bool_and(rate_limit=(id-1)*20 AND rate_limit_burst=(id-1)*40) FROM endpoints`).Scan(&intact); err != nil || !intact {
		t.Fatalf("升级未保留数据 %v", err)
	}
	upgrade, err := os.ReadFile(filepath.Join("..", "sql", "schema", "endpoint_circuit_breaker.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{string(upgrade), "UPDATE endpoints SET circuit_breaker_enabled=true WHERE id=2", string(upgrade)} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.QueryRow(ctx, `SELECT count(*)=2 AND bool_and(circuit_breaker_enabled IS NOT DISTINCT FROM (id=2) AND rate_limit=(id-1)*20) FROM endpoints`).Scan(&intact); err != nil || !intact {
		t.Fatalf("熔断升级未保留旧开关和限流配置 %v", err)
	}
	concurrency, err := os.ReadFile(filepath.Join("..", "sql", "schema", "endpoint_concurrency.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{string(concurrency), "UPDATE endpoints SET max_concurrency=7 WHERE id=2", string(concurrency)} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.QueryRow(ctx, `SELECT count(*)=2 AND bool_and(max_concurrency IS NOT DISTINCT FROM CASE id WHEN 1 THEN 2 ELSE 7 END
		AND circuit_breaker_enabled=(id=2) AND rate_limit=(id-1)*20 AND rate_limit_burst=(id-1)*40) FROM endpoints`).Scan(&intact); err != nil || !intact {
		t.Fatalf("并发升级未保留历史配置或初始并发上限错误 %v", err)
	}
	for _, limit := range []int{0, -1} {
		_, err := conn.Exec(ctx, "UPDATE endpoints SET max_concurrency=$1", limit)
		var dbErr *pgconn.PgError
		if !errors.As(err, &dbErr) || dbErr.Code != "23514" || dbErr.ConstraintName != "endpoints_max_concurrency_check" {
			t.Fatalf("并发上限约束不正确 %d %v", limit, err)
		}
	}
	for _, cfg := range [][2]int{{-1, -2}, {1, 0}, {0, 1}, {10001, 1}, {1, 10001}} {
		_, err := conn.Exec(ctx, "UPDATE endpoints SET rate_limit=$1,rate_limit_burst=$2", cfg[0], cfg[1])
		var dbErr *pgconn.PgError
		if !errors.As(err, &dbErr) || dbErr.Code != "23514" || dbErr.ConstraintName != "endpoints_rate_limit_check" {
			t.Fatalf("限流约束不正确 %v %v", cfg, err)
		}
	}
}

// TestDeliveryLeaseUpgrade 用临时表模拟已有卷，验证重复升级不丢历史数据、不重置租约并保留两条部分索引。
func TestDeliveryLeaseUpgrade(t *testing.T) {
	f := newOrgFixture(t)
	ctx := t.Context()
	script, err := os.ReadFile(filepath.Join("..", "sql", "schema", "delivery_leases.sql"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, f.pool.Config().ConnConfig)
	if err != nil {
		t.Fatal("无法连接临时数据库")
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, `CREATE TEMP TABLE event_deliveries (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), status text NOT NULL);
        INSERT INTO event_deliveries(status) VALUES ('pending'),('succeeded')`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(ctx, string(script)); err != nil {
		t.Fatal(err)
	}
	var token string
	err = conn.QueryRow(ctx, `UPDATE event_deliveries SET generation=2, status='processing', lock_token=gen_random_uuid(),
        locked_until=now()+interval '1 minute' WHERE status='pending' AND generation=1
        AND locked_until IS NULL AND lock_token IS NULL AND next_retry_at IS NULL RETURNING lock_token::text`).Scan(&token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(ctx, string(script)); err != nil {
		t.Fatal(err)
	}
	var retained bool
	err = conn.QueryRow(ctx, `SELECT count(*)=2 AND count(*) FILTER (WHERE status='succeeded' AND generation=1)=1
        AND count(*) FILTER (WHERE status='processing' AND generation=2 AND lock_token=$1 AND locked_until>now())=1
        AND (SELECT count(*)=2 FROM pg_index WHERE indrelid='pg_temp.event_deliveries'::regclass AND indpred IS NOT NULL)
        FROM event_deliveries`, token).Scan(&retained)
	if err != nil || !retained {
		t.Fatalf("重复升级应保留历史状态、租约和索引：%v", err)
	}
	_, err = conn.Exec(ctx, "UPDATE event_deliveries SET generation=0")
	var dbErr *pgconn.PgError
	if !errors.As(err, &dbErr) || dbErr.Code != "23514" {
		t.Fatalf("应拒绝无效代次，实际错误 %v", err)
	}
}

// TestRetryUpgrade 验证存量行默认从零计数，重复执行升级脚本不会重置计数或重开历史死信。
func TestRetryUpgrade(t *testing.T) {
	f := newOrgFixture(t)
	ctx := t.Context()
	script, err := os.ReadFile(filepath.Join("..", "sql", "schema", "delivery_retries.sql"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := f.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err = conn.Exec(ctx, `CREATE TEMP TABLE event_deliveries (status text NOT NULL);
		INSERT INTO event_deliveries VALUES ('dead_letter'),('retry_scheduled')`); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(ctx, string(script)); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(ctx, "UPDATE event_deliveries SET retry_count=3 WHERE status='retry_scheduled'"); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(ctx, string(script)); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = conn.QueryRow(ctx, `SELECT count(*)=2 AND count(*) FILTER(WHERE status='dead_letter' AND retry_count=0)=1
		AND count(*) FILTER(WHERE status='retry_scheduled' AND retry_count=3)=1 FROM event_deliveries`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("重复升级改变了重试状态 %v", err)
	}
	_, err = conn.Exec(ctx, "UPDATE event_deliveries SET retry_count=-1")
	var dbErr *pgconn.PgError
	if !errors.As(err, &dbErr) || dbErr.Code != "23514" {
		t.Fatalf("未拒绝负数重试次数 %v", err)
	}
}

// TestAttemptSchemaUpgrade 模拟已有投递的旧库，验证建表可重复执行，尝试序号与代次各自唯一。
func TestAttemptSchemaUpgrade(t *testing.T) {
	f := newOrgFixture(t)
	ctx := t.Context()
	script, err := os.ReadFile(filepath.Join("..", "sql", "schema", "delivery_attempts.sql"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := f.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	_, err = conn.Exec(ctx, `CREATE SCHEMA old_volume;
		SET search_path TO old_volume;
		CREATE TABLE event_deliveries (id uuid PRIMARY KEY, status text NOT NULL);
		INSERT INTO event_deliveries VALUES (gen_random_uuid(), 'pending')`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, string(script)); err != nil {
		t.Fatal(err)
	}
	var id string
	err = conn.QueryRow(ctx, `INSERT INTO delivery_attempts(delivery_id, generation, attempt_number)
		SELECT id, 3, 1 FROM event_deliveries RETURNING id::text`).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, string(script)); err != nil {
		t.Fatal(err)
	}
	var retained bool
	err = conn.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(a.id=$1 AND a.status='processing'
		AND a.generation=3 AND a.attempt_number=1 AND d.status='pending')
		AND to_regclass('delivery_attempts_delivery_started_idx') IS NOT NULL
		FROM delivery_attempts a JOIN event_deliveries d ON d.id=a.delivery_id`, id).Scan(&retained)
	if err != nil || !retained {
		t.Fatalf("重复升级未保留原有投递、尝试及索引，错误 %v", err)
	}
	for _, tc := range []struct {
		generation, number int
		code               string
	}{
		{3, 2, "23505"}, {4, 1, "23505"}, {0, 2, "23514"}, {4, 0, "23514"},
	} {
		_, err := conn.Exec(ctx, `INSERT INTO delivery_attempts(delivery_id, generation, attempt_number)
			SELECT id, $1, $2 FROM event_deliveries`, tc.generation, tc.number)
		var dbErr *pgconn.PgError
		if !errors.As(err, &dbErr) || dbErr.Code != tc.code {
			t.Fatalf("代次 %d、序号 %d 应触发 %s，实际错误 %v", tc.generation, tc.number, tc.code, err)
		}
	}
}
