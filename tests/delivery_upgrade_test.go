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
