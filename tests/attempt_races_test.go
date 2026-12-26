//go:build integration

package tests

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/dispatcher"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/outbox/repo"
	"github.com/nico-hua/hooklane/internal/worker/executor"
)

// attemptSender 在网络边界统计发送次数，可暂停第一条请求，让其他连接观察和推进执行租约。
type attemptSender struct {
	calls           atomic.Int32
	started, resume chan struct{}
}

// Send 只模拟远端响应，租约、尝试序号和结果回写均通过真实数据库处理。
func (s *attemptSender) Send(ctx context.Context, _ dispatcher.Request) dispatcher.Result {
	if s.calls.Add(1) == 1 && s.started != nil {
		close(s.started)
		select {
		case <-s.resume:
		case <-ctx.Done():
			return dispatcher.Result{ErrorKind: "timeout", Uncertain: true}
		}
	}
	return dispatcher.Result{StatusCode: 200, Duration: 12 * time.Millisecond, HTTPDuration: 10 * time.Millisecond}
}

// claimAttemptLease 按指定代次领取真实执行权，测试全程不依赖后台轮询。
func (c consumerFixture) claimAttemptLease(ctx context.Context, t *testing.T, outboxID, deliveryID pgtype.UUID, generation int32) eventdeliveries.Lease {
	t.Helper()
	lease, result, err := eventdeliveries.NewService(c.pool).Claim(ctx, outboxID, deliveryID, generation, time.Minute)
	if err != nil || result != eventdeliveries.Claimed {
		t.Fatalf("领取第 %d 代投递失败，结果 %s，错误 %v", generation, result, err)
	}
	return lease
}

// expireAttemptLease 只结束当前持有者的租约，保留内存中的原截止时间以验证数据库实时复核。
func (c consumerFixture) expireAttemptLease(ctx context.Context, t *testing.T, lease eventdeliveries.Lease) {
	t.Helper()
	tag, err := c.pool.Exec(ctx, `UPDATE event_deliveries SET locked_until=clock_timestamp()
		WHERE id=$1 AND generation=$2 AND lock_token=$3 AND status='processing'`,
		lease.Delivery.ID, lease.Generation, lease.LockToken)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("结束执行租约失败，错误 %v", err)
	}
}

// recoverAttemptLease 通过恢复事务推进一代，再经 Relay 发布并领取同一投递的新任务。
func (c consumerFixture) recoverAttemptLease(ctx context.Context, t *testing.T, old eventdeliveries.Lease) eventdeliveries.Lease {
	t.Helper()
	rows, err := eventdeliveries.NewService(c.pool).WithMetrics(c.workerMetrics).RecoverExpired(ctx, 1)
	if err != nil || len(rows) != 1 || rows[0].DeliveryID.String() != old.Delivery.ID || rows[0].Generation != old.Generation+1 {
		t.Fatalf("恢复未生成预期的新调度，错误 %v", err)
	}
	if count, err := c.relay.RunOnce(ctx); err != nil || count != 1 {
		t.Fatalf("新调度发布失败，数量 %d，错误 %v", count, err)
	}
	return c.claimAttemptLease(ctx, t, rows[0].OutboxID, rows[0].DeliveryID, rows[0].Generation)
}

// assertOpenAttempt 用另一条连接立即锁住三张表的关联行，验证发送前已经提交且未持锁等待响应。
func (c consumerFixture) assertOpenAttempt(ctx context.Context, t *testing.T, lease eventdeliveries.Lease, outboxStatus string) {
	t.Helper()
	var ok bool
	err := c.pool.QueryRow(ctx, `SELECT d.status='processing' AND d.generation=$2 AND d.lock_token=$3
		AND o.status=$4 AND a.status='processing' AND a.attempt_number=1 AND a.completed_at IS NULL
		AND a.http_status_code IS NULL AND a.error_message IS NULL
		FROM event_deliveries d JOIN outbox_events o ON o.delivery_id=d.id AND o.generation=d.generation
		JOIN delivery_attempts a ON a.delivery_id=d.id AND a.generation=d.generation
		WHERE d.id=$1 FOR UPDATE OF d,o,a NOWAIT`,
		lease.Delivery.ID, lease.Generation, lease.LockToken, outboxStatus).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("执行中的投递、任务或尝试状态不符，或行锁尚未释放，错误 %v", err)
	}
}

// TestAttemptRecoveryRace 首代未发送就中断，第二代执行时过期，旧请求的成功响应不得覆盖第三代执行权。
func TestAttemptRecoveryRace(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	row, _ := c.enqueueLeased(ctx, t, "attempt-race")
	first := c.claimAttemptLease(ctx, t, row.ID, row.DeliveryID, 1)
	c.expireAttemptLease(ctx, t, first)
	probe := &attemptSender{}
	service := eventdeliveries.NewService(c.pool).WithMetrics(c.workerMetrics)
	slots := c.testSlots(t)
	if err := executor.New(service, probe, c.secrets, nil, nil, slots).Execute(ctx, first); err != nil || probe.calls.Load() != 0 {
		t.Fatalf("过期租约不应发送请求，错误 %v", err)
	}
	second := c.recoverAttemptLease(ctx, t, first)
	paused := &attemptSender{started: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan struct{})
	var lateErr error
	// 等待发送开始后，主协程在旧响应返回前触发恢复。
	go func() {
		defer close(done)
		lateErr = executor.New(service, paused, c.secrets, nil, nil, slots).Execute(ctx, second)
	}()
	// 断言中途失败也要取消并回收执行协程，再释放测试容器。
	defer func() {
		cancel()
		<-done
	}()
	select {
	case <-paused.started:
	case <-done:
		t.Fatalf("第二代未进入发送流程，错误 %v", lateErr)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	c.assertOpenAttempt(ctx, t, second, "published")
	c.checkWorkerMetric(t, "delivery_first_attempt_delay_seconds", 1)
	if err := executor.New(service, probe, c.secrets, nil, nil, slots).Execute(ctx, second); err != nil || probe.calls.Load() != 0 {
		t.Fatalf("同一执行权重复调用不应再次发送，错误 %v", err)
	}
	c.expireAttemptLease(ctx, t, second)
	third := c.recoverAttemptLease(ctx, t, second)
	close(paused.resume)
	<-done
	if lateErr != nil || paused.calls.Load() != 1 {
		t.Fatalf("已换代的旧请求应幂等结束，错误 %v", lateErr)
	}
	var intact bool
	err := c.pool.QueryRow(ctx, `SELECT d.status='processing' AND d.generation=3 AND d.lock_token=$2
		AND o.status='published' AND a.status='unknown' AND a.attempt_number=1
		AND a.completed_at IS NOT NULL AND length(a.error_message)>0 AND a.http_status_code IS NULL
		FROM event_deliveries d JOIN outbox_events o ON o.delivery_id=d.id AND o.generation=3
		JOIN delivery_attempts a ON a.delivery_id=d.id AND a.generation=2 WHERE d.id=$1`,
		row.DeliveryID, third.LockToken).Scan(&intact)
	if err != nil || !intact {
		t.Fatalf("旧响应覆盖了中断记录或新代次的执行权，错误 %v", err)
	}
	if err := executor.New(service, probe, c.secrets, nil, nil, slots).Execute(ctx, third); err != nil || probe.calls.Load() != 1 {
		t.Fatalf("第三代应正常发送一次，错误 %v", err)
	}
	err = c.pool.QueryRow(ctx, `SELECT count(*)=2 AND count(*) FILTER
		(WHERE generation=3 AND attempt_number=2 AND status='succeeded')=1
		FROM delivery_attempts WHERE delivery_id=$1`, row.DeliveryID).Scan(&intact)
	if err != nil || !intact {
		t.Fatalf("未创建尝试的首代不应占用尝试序号，错误 %v", err)
	}
	c.checkWorkerMetric(t, "delivery_first_attempt_delay_seconds", 1)
	c.checkWorkerMetric(t, "recoveries_total", 2, "type", "processing")
	c.checkWorkerMetric(t, "delivery_duration_seconds", 1)
	c.checkWorkerMetric(t, "delivery_attempts_total", 1, "result", "unknown")
	c.checkWorkerMetric(t, "delivery_attempts_total", 1, "result", "succeeded")
	c.checkWorkerMetric(t, "deliveries_total", 1, "result", "succeeded")
}

// TestAttemptRollback 分别阻止尝试创建、成功结果提交和故障恢复，验证每次失败都不会留下部分写入。
func TestAttemptRollback(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	row, _ := c.enqueueLeased(ctx, t, "attempt-rollback")
	lease := c.claimAttemptLease(ctx, t, row.ID, row.DeliveryID, 1)
	probe := &attemptSender{}
	exec := executor.New(eventdeliveries.NewService(c.pool).WithMetrics(c.workerMetrics), probe, c.secrets, nil, nil, c.testSlots(t))
	if _, err := c.pool.Exec(ctx, "ALTER TABLE delivery_attempts ADD CONSTRAINT reject_creation CHECK (status <> 'processing')"); err != nil {
		t.Fatal(err)
	}
	if err := exec.Execute(ctx, lease); err == nil || probe.calls.Load() != 0 {
		t.Fatal("创建尝试失败必须返回错误且不能发出请求")
	}
	c.checkWorkerMetric(t, "delivery_first_attempt_delay_seconds", 0)
	if _, err := c.pool.Exec(ctx, `ALTER TABLE delivery_attempts DROP CONSTRAINT reject_creation;
		ALTER TABLE outbox_events ADD CONSTRAINT reject_close CHECK (status <> 'closed')`); err != nil {
		t.Fatal(err)
	}
	if err := exec.Execute(ctx, lease); err == nil || probe.calls.Load() != 1 {
		t.Fatal("请求成功后关闭调度失败必须返回内部错误")
	}
	c.checkWorkerMetric(t, "delivery_first_attempt_delay_seconds", 1)
	c.checkWorkerMetric(t, "deliveries_total", 0, "result", "succeeded")
	c.checkWorkerMetric(t, "delivery_attempts_total", 0, "result", "succeeded")
	c.checkWorkerMetric(t, "delivery_duration_seconds", 0)
	c.assertOpenAttempt(ctx, t, lease, "leased")
	if _, err := c.pool.Exec(ctx, "ALTER TABLE outbox_events DROP CONSTRAINT reject_close"); err != nil {
		t.Fatal(err)
	}
	c.expireAttemptLease(ctx, t, lease)
	c.processingRollback(ctx, t)
	c.assertOpenAttempt(ctx, t, lease, "leased")
	c.recoverAttemptLease(ctx, t, lease)
	var interrupted bool
	err := c.pool.QueryRow(ctx, `SELECT status='unknown' AND completed_at IS NOT NULL AND length(error_message)>0
		FROM delivery_attempts WHERE delivery_id=$1 AND generation=1`, row.DeliveryID).Scan(&interrupted)
	if err != nil || !interrupted {
		t.Fatalf("恢复应将无法确认的请求记为中断，错误 %v", err)
	}
}

// TestAttemptSkippedDelivery 让数据库在租约仍有效时跳过投递更新，零行写入必须报错并回滚尝试结果。
func TestAttemptSkippedDelivery(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	row, _ := c.enqueueLeased(ctx, t, "attempt-skipped-delivery")
	lease := c.claimAttemptLease(ctx, t, row.ID, row.DeliveryID, 1)
	// 序列独立于回滚，用它确认确实执行到了被跳过的那条更新。
	_, err := c.pool.Exec(ctx, `
		CREATE SEQUENCE skipped_delivery_count;
		CREATE FUNCTION skip_delivery_result() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM nextval('skipped_delivery_count');
			RETURN NULL;
		END; $$;
		CREATE TRIGGER skip_delivery_result BEFORE UPDATE ON event_deliveries
		FOR EACH ROW WHEN (NEW.status='succeeded' AND OLD.locked_until>clock_timestamp())
		EXECUTE FUNCTION skip_delivery_result()`)
	if err != nil {
		t.Fatal(err)
	}
	// 即使断言失败，也要在关闭连接池前移除临时故障注入。
	defer func() {
		if _, err := c.pool.Exec(ctx, `DROP TRIGGER skip_delivery_result ON event_deliveries;
			DROP FUNCTION skip_delivery_result(); DROP SEQUENCE skipped_delivery_count`); err != nil {
			t.Error(err)
		}
	}()
	probe := &attemptSender{}
	err = executor.New(eventdeliveries.NewService(c.pool), probe, c.secrets, nil, nil, c.testSlots(t)).Execute(ctx, lease)
	if err == nil || probe.calls.Load() != 1 {
		t.Fatal("租约有效时跳过结果写入必须返回内部错误")
	}
	var skipped bool
	if err := c.pool.QueryRow(ctx, "SELECT is_called AND last_value=1 FROM skipped_delivery_count").Scan(&skipped); err != nil || !skipped {
		t.Fatalf("未按预期跳过一次投递更新，错误 %v", err)
	}
	c.assertOpenAttempt(ctx, t, lease, "leased")
}

// TestAttemptExpiredDuringCommit 在尝试回写和投递终结之间使租约到期，验证事务必须再次检查数据库实时时钟。
func TestAttemptExpiredDuringCommit(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	row, _ := c.enqueueLeased(ctx, t, "attempt-expired-during-commit")
	lease := c.claimAttemptLease(ctx, t, row.ID, row.DeliveryID, 1)
	// 仅在临时库触发。到期时间晚于事务开始时刻，使用 now() 会把失效租约误判为有效。
	_, err := c.pool.Exec(ctx, `
		CREATE FUNCTION expire_during_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			UPDATE event_deliveries SET locked_until=clock_timestamp() WHERE id=NEW.delivery_id;
			RETURN NEW;
		END; $$;
		CREATE TRIGGER expire_during_commit AFTER UPDATE ON delivery_attempts
		FOR EACH ROW WHEN (NEW.status='succeeded') EXECUTE FUNCTION expire_during_commit()`)
	if err != nil {
		t.Fatal(err)
	}
	// 测试结束后清理模拟租约到期的触发器和函数。
	defer func() {
		if _, err := c.pool.Exec(ctx, `DROP TRIGGER expire_during_commit ON delivery_attempts;
			DROP FUNCTION expire_during_commit()`); err != nil {
			t.Error(err)
		}
	}()
	probe := &attemptSender{}
	err = executor.New(eventdeliveries.NewService(c.pool), probe, c.secrets, nil, nil, c.testSlots(t)).Execute(ctx, lease)
	if err != nil || probe.calls.Load() != 1 {
		t.Fatalf("发送后失去执行权应幂等结束，错误 %v", err)
	}
	c.assertOpenAttempt(ctx, t, lease, "leased")
}

// TestAttemptBeforePublish 让执行器早于 Relay 确认发布，验证执行令牌不可替换且迟到的发布回写无法重开任务。
func TestAttemptBeforePublish(t *testing.T) {
	c := newConsumerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	row, _ := c.enqueueLeased(ctx, t, "attempt-before-publish")
	lease := c.claimAttemptLease(ctx, t, row.ID, row.DeliveryID, 1)
	probe := &attemptSender{}
	exec := executor.New(eventdeliveries.NewService(c.pool), probe, c.secrets, nil, nil, c.testSlots(t))
	wrong := lease
	wrong.LockToken = row.LockToken
	if err := exec.Execute(ctx, wrong); err != nil || probe.calls.Load() != 0 {
		t.Fatalf("发布令牌不能替代执行令牌，错误 %v", err)
	}
	if err := exec.Execute(ctx, lease); err != nil || probe.calls.Load() != 1 {
		t.Fatalf("已领取的投递应在发布确认前完成，错误 %v", err)
	}
	assertStaleLease(ctx, t, repo.New(c.pool), row)
	var closed bool
	err := c.pool.QueryRow(ctx, `SELECT d.status='succeeded' AND d.lock_token IS NULL AND d.locked_until IS NULL
		AND o.status='closed' AND o.lock_token IS NULL AND o.locked_until IS NULL
		AND a.status='succeeded' AND a.http_status_code=200 AND a.duration_ms=12
		FROM event_deliveries d JOIN outbox_events o ON o.delivery_id=d.id
		JOIN delivery_attempts a ON a.delivery_id=d.id WHERE o.id=$1`, row.ID).Scan(&closed)
	if err != nil || !closed {
		t.Fatalf("成功结果未原子落库或被迟到的发布回写覆盖，错误 %v", err)
	}
}
