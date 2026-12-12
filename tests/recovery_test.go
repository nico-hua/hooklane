//go:build integration

package tests

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/outbox"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/worker/recovery"
)

// TestRecoveryConsumerRace 在队列检查结束后、恢复事务开始前，让真实消费者抢先取得执行租约。
func TestRecoveryConsumerRace(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	id := c.publishForRecovery(ctx, t, "recovery-race")
	c.agePublications(ctx, t, 1)
	if err := c.inspector.ArchiveTask(queue.QueueName, id); err != nil {
		t.Fatal(err)
	}

	cfg := c.pool.Config()
	var acquisitions atomic.Int32
	checked, proceed := make(chan struct{}), make(chan struct{})
	// 恢复实例单独借用连接。第二次取连接代表已检查归档任务，即将开启复核事务。
	cfg.PrepareConn = func(ctx context.Context, _ *pgx.Conn) (bool, error) {
		if acquisitions.Add(1) == 2 {
			close(checked)
			select {
			case <-proceed:
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
		return true, nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	other := c
	other.pool = pool
	r := other.newRecovery(t, 1)
	var count int
	var scanErr error
	done := make(chan struct{})
	// 主协程在消费者完成领取后才放行恢复事务，再等待它提交。
	go func() {
		defer close(done)
		count, scanErr = r.RecoverPending(ctx)
	}()
	// 测试提前失败时也应先终止扫描，再清理队列和数据库。
	defer func() {
		cancel()
		<-done
	}()
	select {
	case <-checked:
	case <-done:
		t.Fatalf("恢复未进入复核事务，错误 %v", scanErr)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := c.inspector.RunTask(queue.QueueName, id); err != nil {
		t.Fatal(err)
	}
	_, probe, resume := c.startConsumer(t, c.pool, 10*time.Second)
	lease := probe.next(ctx, t)
	close(proceed)
	<-done
	if scanErr != nil || count != 0 {
		t.Fatalf("消费者先取得执行权后不应补发，恢复数 %d，错误 %v", count, scanErr)
	}
	var unchanged bool
	err = c.pool.QueryRow(ctx, `SELECT d.status='processing' AND d.lock_token=$2 AND d.generation=1
		AND o.status='published' AND o.publish_attempts=1 AND o.published_at IS NOT NULL
		FROM outbox_events o JOIN event_deliveries d ON o.delivery_id=d.id WHERE o.id=$1`,
		id, lease.LockToken).Scan(&unchanged)
	if err != nil || !unchanged {
		t.Fatalf("恢复覆盖了已提交的消费结果，错误 %v", err)
	}
	resume()
}

// TestRecoveryRepublished 验证旧队列检查结果无法重置同代已补发的任务。
func TestRecoveryRepublished(t *testing.T) {
	c := newConsumerFixture(t)
	ctx := t.Context()
	id := c.publishForRecovery(ctx, t, "recovery-republished")
	c.agePublications(ctx, t, 1)
	items, err := outbox.ListPendingPublications(ctx, c.pool, outbox.Publication{}, time.Minute, 1)
	if err != nil || len(items) != 1 {
		t.Fatalf("读取旧发布记录失败，错误 %v", err)
	}
	if err := c.inspector.DeleteTask(queue.QueueName, id); err != nil {
		t.Fatal(err)
	}
	if n, err := c.newRecovery(t, 1).RecoverPending(ctx); err != nil || n != 1 {
		t.Fatalf("应重置一次，实际 %d，错误 %v", n, err)
	}
	if n, err := c.relay.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("应补发一次，实际 %d，错误 %v", n, err)
	}
	if changed, err := outbox.ResetPublication(ctx, c.pool, items[0]); err != nil || changed {
		t.Fatalf("旧快照不能再次重置同代任务，错误 %v", err)
	}
	c.verifyRelayTasks(ctx, t, c.inspector, 1)
}

// TestRecoveryRun 在 Redis 不可用且队首调度异常时，验证周期扫描能独立恢复后续执行租约并响应停机。
func TestRecoveryRun(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	pending := c.publishForRecovery(ctx, t, "run-pending")
	c.agePublications(ctx, t, 1)
	var target string
	for i, key := range []string{"closed", "expired"} {
		row, _ := c.enqueueLeased(ctx, t, key)
		_, result, err := eventdeliveries.NewService(c.pool).Claim(ctx, row.ID, row.DeliveryID, 1, time.Minute)
		if err != nil || result != eventdeliveries.Claimed {
			t.Fatalf("测试领取失败，结果 %s，错误 %v", result, err)
		}
		if i == 0 {
			if _, err := c.pool.Exec(ctx, "UPDATE outbox_events SET status='closed' WHERE id=$1", row.ID); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := c.pool.Exec(ctx, "UPDATE event_deliveries SET locked_until=clock_timestamp() WHERE id=$1", row.DeliveryID); err != nil {
			t.Fatal(err)
		}
		target = row.DeliveryID.String()
	}
	r, err := recovery.New(c.pool, queue.Config{Addr: "127.0.0.1:1"}, recovery.Config{
		Interval: 20 * time.Millisecond, BatchSize: 1, PendingTimeout: time.Minute,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	// 使用正式调度入口并等待两个后台循环共同退出。
	go func() {
		defer close(done)
		r.Run(ctx)
	}()
	// 停机时须先释放扫描协程，再关闭 Redis 连接池。
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Error("恢复循环未及时退出")
		}
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	}()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var ok bool
		err := c.pool.QueryRow(ctx, `SELECT d.generation=2 AND d.status='pending' AND o.status='published'
			FROM event_deliveries d, outbox_events o WHERE d.id=$1 AND o.id=$2`, target, pending).Scan(&ok)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("队首异常或 Redis 故障阻塞了正常的过期回收")
		}
	}
}
