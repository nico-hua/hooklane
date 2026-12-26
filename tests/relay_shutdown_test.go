//go:build integration

package tests

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/worker/producer"
)

// gatedPublisher 让测试在发布期间控制批次推进，便于从独立连接核对实际已提交的租约。
type gatedPublisher struct {
	started chan queue.Task
	resume  chan struct{}
}

// Pending 在排空测试中持续报告空队列，让在途发布只受测试闸门控制。
func (p gatedPublisher) Pending(ctx context.Context) (int, error) {
	return 0, ctx.Err()
}

// Enqueue 通知测试任务已进入发布阶段，等待人工放行或 Relay 取消。
func (p gatedPublisher) Enqueue(ctx context.Context, task queue.Task) error {
	select {
	case p.started <- task:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-p.resume:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestRelayDrain 验证积压时按并发容量领取，停止后排空在途任务，超时则留下可恢复的租约。
func TestRelayDrain(t *testing.T) {
	f := newOrgFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	owner, org, project := f.endpointProject(ctx, t, "drain@example.com")
	base := projectBase(org, project)
	for i := range 9 {
		target := fmt.Sprintf(`{"name":"发布%d","target_url":"https://example.com/%d"}`, i, i)
		f.subscribedEndpoint(ctx, t, base, owner.token, target, allEvents)
	}
	eventResponse(t, f.withIdempotencyKey("drain").call(ctx, "POST", base+"/events", owner.token, paidEvent), 202)
	gate := gatedPublisher{started: make(chan queue.Task), resume: make(chan struct{})}
	cfg := producer.Config{
		BatchSize: 50, PublishConcurrency: 2, PublishTimeout: 15 * time.Second,
		LeaseDuration: time.Minute, PollInterval: time.Second, QueueHighWatermark: 200, QueueLowWatermark: 100,
	}
	relay, err := producer.NewRelay(f.pool, gate, cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	// 取得数据库快照，检查发布阶段没有未提交的领取事务或超容量的进程内排队。
	check := func(ready, leased, published int) {
		t.Helper()
		var r, l, p int
		err := f.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status='ready' AND publish_attempts=0),
            count(*) FILTER (WHERE status='leased' AND lock_token IS NOT NULL AND locked_until IS NOT NULL),
            count(*) FILTER (WHERE status='published' AND publish_attempts=1)
            FROM outbox_events`).Scan(&r, &l, &p)
		if err != nil || r != ready || l != leased || p != published {
			t.Fatalf("预期待领/在途/确认 %d/%d/%d，实际 %d/%d/%d，错误 %v", ready, leased, published, r, l, p, err)
		}
	}
	seen := map[string]bool{}
	// 第二次启动停在第一个批次，模拟关停时队列始终没有响应。
	for _, drain := range []bool{true, false} {
		runCtx, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		// 先等本轮 Relay 退出，再复用同一个连接池和发布器。
		go func() {
			defer close(done)
			relay.Run(runCtx)
		}()
		// 测试中途失败时也要回收 Relay，避免后台访问已关闭的测试数据库。
		defer func() {
			stop()
			<-done
		}()
		batches := 1
		if drain {
			batches = 3
		}
		for batch := range batches {
			for range 2 {
				select {
				case task := <-gate.started:
					if seen[task.OutboxID] {
						t.Fatal("任务被重复发布")
					}
					seen[task.OutboxID] = true
				case <-ctx.Done():
					t.Fatal("超时未等到预期的两个并发发布")
				}
			}
			check(9-len(seen), 2, len(seen)-2)
			if batch == batches-1 {
				stop()
			}
			if drain {
				for range 2 {
					select {
					case gate.resume <- struct{}{}:
					case <-done:
						t.Fatal("排空期限内不应取消在途发布")
					case <-ctx.Done():
						t.Fatal("批次放行超时")
					}
				}
			}
		}
		select {
		case <-done:
		case <-time.After(9 * time.Second):
			t.Fatal("未在排空期限后及时取消发布")
		}
		if drain {
			check(3, 0, 6)
		} else {
			check(1, 2, 6)
		}
	}
}
