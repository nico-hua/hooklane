// Package producer 负责轮询 Outbox、并发发布投递任务并回写发布结果。
package producer

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/outbox/repo"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/tracing"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Config 限定单个 Relay 的领取规模、队列水位、租约和发布时间。
type Config struct {
	PollInterval       time.Duration
	BatchSize          int
	LeaseDuration      time.Duration
	PublishConcurrency int
	PublishTimeout     time.Duration
	QueueHighWatermark int
	QueueLowWatermark  int
}

// Validate 检查调度参数，为领取和回写各预留至少四分之一的租约时间。
func (c Config) Validate() error {
	switch {
	case c.PollInterval < time.Millisecond || c.PollInterval > time.Hour:
		return errors.New("OUTBOX_POLL_INTERVAL 必须在 1ms 到 1h 之间")
	case c.BatchSize < 1 || c.BatchSize > 500:
		return errors.New("OUTBOX_BATCH_SIZE 必须在 1 到 500 之间")
	case c.PublishConcurrency < 1 || c.PublishConcurrency > 128:
		return errors.New("OUTBOX_PUBLISH_CONCURRENCY 必须在 1 到 128 之间")
	case c.PublishTimeout < time.Millisecond || c.PublishTimeout > time.Minute:
		return errors.New("OUTBOX_PUBLISH_TIMEOUT 必须在 1ms 到 1m 之间")
	case c.LeaseDuration < 2*c.PublishTimeout || c.LeaseDuration > 24*time.Hour:
		return errors.New("OUTBOX_LEASE_DURATION 至少为发布超时的两倍且不能超过 24h")
	case c.QueueLowWatermark < 0 || c.QueueLowWatermark >= c.QueueHighWatermark:
		return errors.New("队列水位必须满足 0 <= OUTBOX_QUEUE_LOW_WATERMARK < OUTBOX_QUEUE_HIGH_WATERMARK")
	}
	return nil
}

// Publisher 在领取前查询待消费数量，领取后并发入队，两种操作均需响应上下文取消。
type Publisher interface {
	Pending(context.Context) (int, error)
	Enqueue(context.Context, queue.Task) error
}

// Relay 只负责领取和发布，连接池和发布客户端由启动进程持有。
type Relay struct {
	metrics          *metrics.Worker
	queries          *repo.Queries
	publisher        Publisher
	cfg              Config
	logger           *slog.Logger
	batch            chan struct{}
	cursor           pgtype.UUID
	paused           bool
	inspectionFailed bool
}

// NewRelay 校验配置并绑定独立的短 SQL 操作，构造时不探测队列可用性。
func NewRelay(pool *pgxpool.Pool, publisher Publisher, cfg Config, logger *slog.Logger) (*Relay, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &Relay{queries: repo.New(pool), publisher: publisher, cfg: cfg, logger: logger, batch: make(chan struct{}, 1)}, nil
}

// WithMetrics 在启动前绑定当前进程的指标，已有游标和批次互斥状态不变。
func (r *Relay) WithMetrics(m *metrics.Worker) *Relay {
	r.metrics = m
	return r
}

// Run 收到退出信号后立即取消领取，给已领取的任务五秒排空，最后等待所有发布协程退出。
func (r *Relay) Run(ctx context.Context) {
	work, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	done := make(chan struct{})
	// 只有此协程执行轮询。关闭 done 时已回收最后一个批次的全部协程。
	go func() {
		defer close(done)
		r.loop(ctx, work)
	}()
	<-ctx.Done()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		r.logger.WarnContext(ctx, "Relay 排空超时，取消剩余任务")
		cancel()
		<-done
	}
}

// loop 有积压时连续领取，空闲时等待轮询间隔，依赖故障时逐步降低领取频率。
func (r *Relay) loop(ctx, work context.Context) {
	var failures int32
	for ctx.Err() == nil {
		n, err := r.runOnce(ctx, work)
		if ctx.Err() != nil {
			return
		}
		wait := r.cfg.PollInterval
		if err != nil {
			failures = min(failures+1, 7)
			wait = max(wait, retryDelay(failures))
		} else {
			failures = 0
			if n > 0 {
				continue
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// RunOnce 领取并处理一批，返回领取数量及批次错误。调用方取消时同时停止领取和发布。
func (r *Relay) RunOnce(ctx context.Context) (int, error) {
	return r.runOnce(ctx, ctx)
}

// runOnce 只领取能立即发布的任务。sqlc 读完单条领取语句的结果后，隐式事务已经结束。
func (r *Relay) runOnce(ctx, work context.Context) (int, error) {
	// 同一实例的轮询和 RunOnce 共享水位与游标，前一批回写后才能再次估算容量。
	select {
	case r.batch <- struct{}{}:
		// 出错或取消时也允许后续批次进入。
		defer func() { <-r.batch }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	limit, err := r.claimLimit(ctx)
	if err != nil || limit == 0 {
		return 0, err
	}
	rows, err := r.claim(ctx, limit)
	if err != nil {
		if ctx.Err() == nil {
			r.logger.ErrorContext(ctx, "Outbox 领取失败")
		}
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	r.logger.InfoContext(ctx, "已领取 Outbox 任务", "count", len(rows))
	var wg sync.WaitGroup
	results := make([]error, len(rows))
	for i, row := range rows {
		// 每个协程独占一个结果位置，批次结束后主协程才读取结果。
		wg.Go(func() {
			results[i] = r.publish(work, row)
		})
	}
	wg.Wait()
	return len(rows), errors.Join(results...)
}

// publish 入队与回写分别设限。确认失败时不主动重发，保留租约等待到期恢复。
func (r *Relay) publish(ctx context.Context, row repo.ClaimOutboxEventsRow) error {
	task := queue.Task{OutboxID: row.ID.String(), DeliveryID: row.DeliveryID.String(), Generation: row.Generation}
	// 同批任务可能属于不同事件。只从当前行恢复父节点，沿用发布协程的排空和取消信号。
	ctx = tracing.Restore(ctx, row.TraceParent, row.TraceState)
	ctx, span := tracing.Start(ctx, "outbox.publish", trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(attribute.String("outbox_id", task.OutboxID), attribute.String("delivery_id", task.DeliveryID),
			attribute.Int("generation", int(task.Generation)), attribute.Int("publish_attempt", int(row.PublishAttempts))))
	defer span.End()
	logger := r.logger.With("outbox_id", task.OutboxID, "delivery_id", task.DeliveryID, "generation", task.Generation, "attempt", row.PublishAttempts)
	sendCtx, cancel := context.WithTimeout(ctx, r.cfg.PublishTimeout)
	sendCtx, enqueue := tracing.Start(sendCtx, "asynq.enqueue", trace.WithSpanKind(trace.SpanKindClient))
	sendErr := r.publisher.Enqueue(sendCtx, task)
	cancel()
	var reason string
	if sendErr != nil {
		reason = failureReason(sendErr)
		tracing.Fail(enqueue, reason)
	}
	enqueue.End()
	if ctx.Err() != nil {
		tracing.Fail(span, "publish_canceled")
		logger.WarnContext(ctx, "发布中断，等待租约恢复")
		return ctx.Err()
	}

	dbCtx, cancelWrite := context.WithTimeout(ctx, r.dbTimeout())
	defer cancelWrite()
	var n int64
	var err error
	if sendErr == nil {
		n, err = r.queries.MarkOutboxPublished(dbCtx, repo.MarkOutboxPublishedParams{ID: row.ID, LockToken: row.LockToken})
	} else {
		delay := retryDelay(row.PublishAttempts)
		logger.WarnContext(ctx, "Outbox 发布失败", "reason", reason, "retry_delay", delay)
		n, err = r.queries.ReleaseOutboxEvent(dbCtx, repo.ReleaseOutboxEventParams{
			ID: row.ID, LockToken: row.LockToken, RetryDelay: interval(delay),
			LastError: pgtype.Text{String: reason, Valid: true},
		})
	}
	if err != nil {
		tracing.Fail(span, "publish_write_failed")
		logger.ErrorContext(ctx, "Outbox 状态回写失败，等待租约恢复", "enqueued", sendErr == nil)
		return err
	}
	if n != 1 {
		tracing.Fail(span, "publish_lease_lost")
		logger.WarnContext(ctx, "Outbox 租约已失效，放弃回写", "enqueued", sendErr == nil)
		return errors.New("Outbox 租约已失效")
	}
	r.metrics.Publish(sendErr == nil)
	if sendErr == nil {
		logger.InfoContext(ctx, "Outbox 发布成功")
	} else {
		tracing.Fail(span, reason)
	}
	return sendErr
}

// dbTimeout 限制领取和回写各自等待连接与执行 SQL 的总时间。
func (r *Relay) dbTimeout() time.Duration {
	return min(3*time.Second, r.cfg.LeaseDuration/4)
}

// interval 将持续时间转换为数据库支持的微秒间隔，绝对时间统一由 PostgreSQL 计算。
func interval(d time.Duration) pgtype.Interval {
	return pgtype.Interval{Microseconds: d.Microseconds(), Valid: true}
}

// retryDelay 从一秒开始指数退避，限制指数后再移位，达到上限后仍保留随机抖动。
func retryDelay(attempt int32) time.Duration {
	base := time.Second << (min(max(attempt, 1), 7) - 1)
	if base >= time.Minute {
		return 45*time.Second + rand.N(15*time.Second)
	}
	return base + rand.N(base/2)
}

// failureReason 只保留有界的错误分类，丢弃可能包含凭据、地址和响应内容的错误原文。
func failureReason(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "enqueue_timeout"
	case errors.Is(err, context.Canceled):
		return "enqueue_canceled"
	case errors.Is(err, ErrTaskConflict):
		return "task_id_conflict"
	default:
		return "enqueue_failed"
	}
}
