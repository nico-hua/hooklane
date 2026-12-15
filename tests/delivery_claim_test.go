//go:build integration

package tests

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	outboxrepo "github.com/nico-hua/hooklane/internal/outbox/repo"
)

// TestDeliveryClaim 只在独立 PostgreSQL 中构造投递，验证执行权、发布回写、代次和资源归属。
func TestDeliveryClaim(t *testing.T) {
	f := newOrgFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	owner, org, project := f.endpointProject(ctx, t, "delivery-claim@example.com")
	base := projectBase(org, project)
	f.subscribedEndpoint(ctx, t, base, owner.token, newEndpoint, allEvents)
	for i := range 3 {
		sender := f.withIdempotencyKey(fmt.Sprintf("claim-%d", i))
		event := eventResponse(t, sender.call(ctx, "POST", base+"/events", owner.token, paidEvent), 202)
		if len(f.initialOutbox(ctx, t, event)) != 1 {
			t.Fatal("每条事件应生成一个待发布任务")
		}
	}
	q := outboxrepo.New(f.pool)
	rows, err := q.ClaimOutboxEvents(ctx, outboxrepo.ClaimOutboxEventsParams{
		BatchSize: 3, LeaseDuration: pgtype.Interval{Microseconds: time.Minute.Microseconds(), Valid: true},
	})
	if err != nil || len(rows) != 3 {
		t.Fatalf("应取得三条发布租约，实际 %d 条，错误 %v", len(rows), err)
	}
	f.concurrentDeliveryClaim(ctx, t, rows[0])
	f.deliveryClaimStates(ctx, t, rows[1])

	// 用另一条投递的 Outbox 伪造任务，再分别构造订阅不属于端点和端点不属于事件项目的记录。
	row := rows[2]
	f.expectNoDeliveryClaim(ctx, t, rows[0].ID, row.DeliveryID, 1, eventdeliveries.Invalid)
	other, otherOrg, otherProject := f.endpointProject(ctx, t, "delivery-other@example.com")
	ep, sub := f.subscribedEndpoint(ctx, t, projectBase(otherOrg, otherProject), other.token, newEndpoint, allEvents)
	if _, err := f.pool.Exec(ctx, "UPDATE event_deliveries SET subscription_id=$2 WHERE id=$1", row.DeliveryID, sub); err != nil {
		t.Fatal(err)
	}
	f.expectNoDeliveryClaim(ctx, t, row.ID, row.DeliveryID, 1, eventdeliveries.Invalid)
	// 复合外键先拦截只更换端点的写入，再同时更换密钥引用，确保仍能独立验证项目边界。
	_, err = f.pool.Exec(ctx, "UPDATE event_deliveries SET endpoint_id=$2 WHERE id=$1", row.DeliveryID, ep)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" || pgErr.ConstraintName != "event_deliveries_endpoint_secret_fkey" {
		t.Fatal("数据库未拒绝把已有密钥绑定到另一个端点")
	}
	tag, err := f.pool.Exec(ctx, `UPDATE event_deliveries d SET endpoint_id=k.endpoint_id,signing_secret_id=k.id
        FROM endpoint_secrets k WHERE d.id=$1 AND k.endpoint_id=$2`, row.DeliveryID, ep)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("未能构造跨项目投递记录，错误 %v", err)
	}
	f.expectNoDeliveryClaim(ctx, t, row.ID, row.DeliveryID, 1, eventdeliveries.Invalid)
}

// concurrentDeliveryClaim 让多个独立服务同时处理一条尚在发布中的任务，确认只有一个持有执行权。
func (f orgFixture) concurrentDeliveryClaim(ctx context.Context, t *testing.T, row outboxrepo.ClaimOutboxEventsRow) {
	t.Helper()
	var attempts [8]struct {
		lease  eventdeliveries.Lease
		result eventdeliveries.ClaimResult
		err    error
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range attempts {
		// 统一放行，结果按下标独立保存，主协程等待所有数据库事务结束。
		wg.Go(func() {
			<-start
			s := eventdeliveries.NewService(f.pool)
			attempts[i].lease, attempts[i].result, attempts[i].err = s.Claim(ctx, row.ID, row.DeliveryID, 1, 30*time.Second)
		})
	}
	close(start)
	wg.Wait()
	var winner eventdeliveries.Lease
	for _, a := range attempts {
		if a.err != nil {
			t.Fatal(a.err)
		}
		if a.result == eventdeliveries.Duplicate && a.lease == (eventdeliveries.Lease{}) {
			continue
		}
		if a.result != eventdeliveries.Claimed || !a.lease.LockToken.Valid || winner.LockToken.Valid {
			t.Fatalf("只有一个消费者应获得执行令牌，其余消费者应识别重复任务，实际 %s", a.result)
		}
		winner = a.lease
	}
	if winner.Delivery.ID != row.DeliveryID.String() || winner.Delivery.Status != "processing" ||
		winner.Delivery.TargetURL != endpointURL || winner.Generation != 1 || winner.LockToken == row.LockToken {
		t.Fatal("领取结果未包含正确的投递快照、代次和独立执行令牌")
	}
	// 确认领取事务已经提交，Relay 原有租约仍能正常确认发布。
	q := outboxrepo.New(f.pool)
	n, err := q.MarkOutboxPublished(ctx, outboxrepo.MarkOutboxPublishedParams{ID: row.ID, LockToken: row.LockToken})
	if err != nil || n != 1 {
		t.Fatalf("消费者抢先领取后 Relay 仍应能确认发布，实际回写 %d 行，错误 %v", n, err)
	}
	f.expectNoDeliveryClaim(ctx, t, row.ID, row.DeliveryID, 1, eventdeliveries.Duplicate)
	tag, err := f.pool.Exec(ctx, `UPDATE event_deliveries SET locked_until=clock_timestamp()
		WHERE id=$1 AND lock_token=$2 AND locked_until=$3 AND locked_until>clock_timestamp()
		AND status='processing' AND generation=1 AND updated_at>created_at`,
		row.DeliveryID, winner.LockToken, winner.LockedUntil)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("发布确认和重复任务不应替换执行租约，错误 %v", err)
	}
	f.expectNoDeliveryClaim(ctx, t, row.ID, row.DeliveryID, 1, eventdeliveries.RecoveryRequired)
}

// deliveryClaimStates 验证终态、调度尚未就绪、旧代次和超前代次均不会使投递意外进入执行阶段。
func (f orgFixture) deliveryClaimStates(ctx context.Context, t *testing.T, row outboxrepo.ClaimOutboxEventsRow) {
	t.Helper()
	id := row.DeliveryID
	f.expectNoDeliveryClaim(ctx, t, row.ID, id, 2, eventdeliveries.Future)
	for _, tc := range []struct {
		status string
		want   eventdeliveries.ClaimResult
	}{
		{"succeeded", eventdeliveries.Duplicate},
		{"dead_letter", eventdeliveries.Duplicate},
		{"retry_scheduled", eventdeliveries.NotReady},
	} {
		if _, err := f.pool.Exec(ctx, "UPDATE event_deliveries SET status=$2 WHERE id=$1", id, tc.status); err != nil {
			t.Fatal(err)
		}
		f.expectNoDeliveryClaim(ctx, t, row.ID, id, 1, tc.want)
	}
	if _, err := f.pool.Exec(ctx, "UPDATE event_deliveries SET status='pending' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	// 关闭调度时故意保留尚未过期的发布令牌，验证迟到回写即使令牌相符也无法覆盖终态。
	if _, err := f.pool.Exec(ctx, "UPDATE outbox_events SET status='closed' WHERE id=$1", row.ID); err != nil {
		t.Fatal(err)
	}
	assertStaleLease(ctx, t, outboxrepo.New(f.pool), row)
	f.expectNoDeliveryClaim(ctx, t, row.ID, id, 1, eventdeliveries.Closed)

	// 推进投递代次并生成第二条调度记录。即使篡改旧消息的代次，也不能用首代 Outbox 领取新任务。
	if _, err := f.pool.Exec(ctx, "UPDATE event_deliveries SET generation=2 WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	var next pgtype.UUID
	if err := f.pool.QueryRow(ctx, "INSERT INTO outbox_events (delivery_id,generation) VALUES ($1,2) RETURNING id", id).Scan(&next); err != nil {
		t.Fatal(err)
	}
	f.expectNoDeliveryClaim(ctx, t, row.ID, id, 1, eventdeliveries.Stale)
	f.expectNoDeliveryClaim(ctx, t, row.ID, id, 2, eventdeliveries.Invalid)
	f.expectNoDeliveryClaim(ctx, t, next, id, 2, eventdeliveries.NotReady)
	if _, err := f.pool.Exec(ctx, "UPDATE outbox_events SET status='published',published_at=now() WHERE id=$1", next); err != nil {
		t.Fatal(err)
	}
	lease, result, err := eventdeliveries.NewService(f.pool).Claim(ctx, next, id, 2, 30*time.Second)
	if err != nil || result != eventdeliveries.Claimed || lease.Generation != 2 || !lease.LockToken.Valid {
		t.Fatalf("当前代次发布后应能正常领取，实际 %s，错误 %v", result, err)
	}
	f.expectNoDeliveryClaim(ctx, t, row.ID, id, 1, eventdeliveries.Stale)
}

// expectNoDeliveryClaim 同时校验领取结果和投递行版本，拒绝任务时不得泄露令牌或改变投递状态。
func (f orgFixture) expectNoDeliveryClaim(ctx context.Context, t *testing.T, outboxID, deliveryID pgtype.UUID, generation int32, want eventdeliveries.ClaimResult) {
	t.Helper()
	const version = "SELECT xmin::text FROM event_deliveries WHERE id=$1"
	var before, after string
	if err := f.pool.QueryRow(ctx, version, deliveryID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	lease, result, err := eventdeliveries.NewService(f.pool).Claim(ctx, outboxID, deliveryID, generation, 30*time.Second)
	if err != nil || result != want || lease != (eventdeliveries.Lease{}) {
		t.Fatalf("预期 %s 且无执行权，实际 %s，错误 %v", want, result, err)
	}
	if err := f.pool.QueryRow(ctx, version, deliveryID).Scan(&after); err != nil || before != after {
		t.Fatalf("未领取时投递行不应被更新，错误 %v", err)
	}
}
