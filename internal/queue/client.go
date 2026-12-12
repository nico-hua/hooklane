package queue

import (
	"context"
	"encoding/json/v2"
	"errors"
	"time"

	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
)

// Config 指定 Worker 使用的 Redis 实例和逻辑数据库。
type Config struct {
	Addr     string
	Password string
	DB       int
}

// ErrTaskConflict 表示队列中同 ID 的任务与本次调度内容不符。
var ErrTaskConflict = errors.New("Asynq 任务 ID 已被其他任务占用")

// Client 持有发布和冲突核验共用的 Redis 连接池，可供多个发布协程并发使用。
type Client struct {
	redis   *redis.Client
	asynq   *asynq.Client
	timeout time.Duration
}

// NewClient 延迟到首次发布时连接 Redis，关闭客户端内部重试，由 Relay 统一退避。
func NewClient(cfg Config, timeout time.Duration) *Client {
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
	return &Client{redis: rdb, asynq: asynq.NewClientFromRedisClient(rdb), timeout: timeout}
}

// Close 在所有发布协程退出后由 Worker 调用。Asynq 借用连接池，不负责关闭它。
func (c *Client) Close() error {
	return c.redis.Close()
}

// Enqueue 使用稳定的 Outbox ID 入队，只有核实已存在相同任务时才能把冲突视为成功。
func (c *Client) Enqueue(ctx context.Context, task Task) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	if task.OutboxID == "" || task.DeliveryID == "" || task.Generation < 1 {
		return errors.New("投递任务标识或代次无效")
	}
	payload, err := json.Marshal(task)
	if err != nil {
		return errors.New("投递任务编码失败")
	}
	_, err = c.asynq.EnqueueContext(ctx, asynq.NewTask(TaskType, payload),
		asynq.Queue(QueueName), asynq.TaskID(task.OutboxID), asynq.MaxRetry(maxRetries))
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !errors.Is(err, asynq.ErrTaskIDConflict) {
		return errors.New("Asynq 入队失败")
	}

	inspector := c.inspector(ctx)
	info, err := inspector.GetTaskInfo(QueueName, task.OutboxID)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return errors.New("Asynq 任务冲突核验失败")
	}
	if !task.matches(info) {
		return ErrTaskConflict
	}
	switch info.State {
	case asynq.TaskStateArchived:
		// 上次入队结果不确定，任务可能在 Outbox 退回 ready 期间耗尽重试。
		// Relay 重新领取并核实同一代次后，必须让它真正回到待消费队列。
		if err := inspector.RunTask(QueueName, task.OutboxID); err != nil {
			return errors.New("恢复已归档的投递任务失败")
		}
	case asynq.TaskStateActive:
		// 最后一次尝试可能刚读到 ready、即将归档。让 Relay 稍后核实最终状态。
		if info.Retried >= min(info.MaxRetry, maxRetries) {
			return errors.New("投递任务最后一次尝试尚未结束")
		}
	case asynq.TaskStatePending, asynq.TaskStateRetry, asynq.TaskStateScheduled:
	default:
		return ErrTaskConflict
	}
	return ctx.Err()
}

// inspector 给本次核验的客户端副本绑定截止时间，借用原有连接池且不影响其他发布。
func (c *Client) inspector(ctx context.Context) *asynq.Inspector {
	view := c.redis.WithTimeout(c.redis.Options().ReadTimeout)
	view.AddHook(inspectionHook{ctx: ctx})
	return asynq.NewInspectorFromRedisClient(view)
}

// inspectionHook 仅在一次同步核验期间有效，使 Inspector 的 Redis 命令与入队共用超时预算。
type inspectionHook struct {
	ctx context.Context
}

// ProcessHook 将发布上下文传递给 Inspector 发起的查询和脚本。
func (h inspectionHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	// 用调用方的截止时间约束每条命令的连接获取与网络读写。
	return func(_ context.Context, cmd redis.Cmder) error {
		return next(h.ctx, cmd)
	}
}

// DialHook 保留连接池的拨号行为，调用命令已携带发布上下文。
func (inspectionHook) DialHook(next redis.DialHook) redis.DialHook {
	return next
}

// ProcessPipelineHook 保留连接初始化时使用的管道操作。
func (inspectionHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
