package producer

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/hibiken/asynq"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/queue/inspection"
	"github.com/redis/go-redis/v9"
)

// ErrTaskConflict 表示队列中同 ID 的任务与本次调度内容不符。
var ErrTaskConflict = errors.New("Asynq 任务 ID 已被其他任务占用")

// Client 持有水位查询、发布及冲突核验共用的 Redis 连接池，可供多个发布协程并发使用。
type Client struct {
	redis   *redis.Client
	timeout time.Duration
}

// NewClient 首次操作时才连接 Redis，关闭客户端内部重试，由 Relay 统一退避。
func NewClient(cfg queue.Config, timeout time.Duration) *Client {
	// Context 取消不会缩短已开始的套接字读写期限。单次网络等待另设上限，避免阻塞停机。
	ioTimeout := min(timeout, 5*time.Second)
	rdb := redis.NewClient(&redis.Options{
		Addr:                  cfg.Addr,
		Password:              cfg.Password,
		DB:                    cfg.DB,
		MaxRetries:            -1,
		ContextTimeoutEnabled: true,
		DialTimeout:           ioTimeout,
		ReadTimeout:           ioTimeout,
		WriteTimeout:          ioTimeout,
		PoolTimeout:           ioTimeout,
	})
	return &Client{redis: rdb, timeout: timeout}
}

// Close 在所有发布协程退出后由 Worker 调用。Asynq 借用连接池，不负责关闭它。
func (c *Client) Close() error {
	return c.redis.Close()
}

// Pending 只统计 delivery 队列中等待消费的任务，查询与发布共用连接池。
func (c *Client) Pending(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, min(c.timeout, 3*time.Second))
	defer cancel()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	inspector := inspection.New(ctx, c.redis)
	// 当前版本的 GetQueueInfo 未将缺失队列映射为公开哨兵错误，通过已登记的队列确认首次启动。
	queues, err := inspector.Queues()
	if err != nil {
		return 0, errors.New("无法查询 Asynq 队列列表")
	}
	if !slices.Contains(queues, queue.QueueName) {
		return 0, ctx.Err()
	}
	info, err := inspector.GetQueueInfo(queue.QueueName)
	if err != nil {
		return 0, errors.New("无法查询 Asynq 队列积压")
	}
	return info.Pending, ctx.Err()
}

// Enqueue 使用稳定的 Outbox ID 入队，只有核实已存在相同任务时才能把冲突视为成功。
func (c *Client) Enqueue(ctx context.Context, task queue.Task) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	payload, err := task.Encode()
	if err != nil {
		return err
	}
	// Asynq 会在客户端内缓存已登记的队列。复用连接池并为每次入队重新登记，避免 Redis 数据丢失后队列一直不可见。
	client := asynq.NewClientFromRedisClient(c.redis)
	_, err = client.EnqueueContext(ctx, asynq.NewTask(queue.TaskType, payload),
		asynq.Queue(queue.QueueName), asynq.TaskID(task.OutboxID), asynq.MaxRetry(queue.MaxRetries))
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !errors.Is(err, asynq.ErrTaskIDConflict) {
		return errors.New("Asynq 入队失败")
	}

	inspector := inspection.New(ctx, c.redis)
	info, err := inspector.GetTaskInfo(queue.QueueName, task.OutboxID)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return errors.New("Asynq 任务冲突核验失败")
	}
	if !inspection.Matches(task, info) {
		return ErrTaskConflict
	}
	switch info.State {
	case asynq.TaskStateArchived:
		// 上次入队结果不确定，任务可能在 Outbox 退回 ready 期间耗尽重试。
		// Relay 重新领取并核实同一代次后，必须让它真正回到待消费队列。
		if err := inspector.RunTask(queue.QueueName, task.OutboxID); err != nil {
			return errors.New("恢复已归档的投递任务失败")
		}
	case asynq.TaskStateActive:
		// 最后一次尝试可能刚读到 ready、即将归档。让 Relay 稍后核实最终状态。
		if info.Retried >= min(info.MaxRetry, queue.MaxRetries) {
			return errors.New("投递任务最后一次尝试尚未结束")
		}
	case asynq.TaskStatePending, asynq.TaskStateRetry, asynq.TaskStateScheduled:
	default:
		return ErrTaskConflict
	}
	return ctx.Err()
}
