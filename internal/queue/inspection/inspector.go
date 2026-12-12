// Package inspection 为发布冲突检查和故障恢复提供同一套 Asynq 任务核验规则。
package inspection

import (
	"context"

	"github.com/hibiken/asynq"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/redis/go-redis/v9"
)

// Matches 只接受队列、标识、类型和全部消息字段都一致的任务，允许 JSON 字段顺序不同。
func Matches(task queue.Task, info *asynq.TaskInfo) bool {
	if info == nil || info.Queue != queue.QueueName || info.ID != task.OutboxID || info.Type != queue.TaskType {
		return false
	}
	existing, err := queue.DecodeTask(info.Payload)
	return err == nil && existing == task
}

// New 为本次核验绑定调用方的截止时间，借用 Redis 连接池，使用后由池的持有者统一关闭。
func New(ctx context.Context, client *redis.Client) *asynq.Inspector {
	view := client.WithTimeout(client.Options().ReadTimeout)
	view.AddHook(inspectionHook{ctx: ctx})
	return asynq.NewInspectorFromRedisClient(view)
}

// inspectionHook 仅在一次同步核验期间有效，使 Inspector 的 Redis 命令与调用方共用超时预算。
type inspectionHook struct {
	ctx context.Context
}

// ProcessHook 将本次核验的上下文传递给 Inspector 发起的查询和脚本。
func (h inspectionHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	// 用调用方的截止时间约束每条命令的连接获取与网络读写。
	return func(_ context.Context, cmd redis.Cmder) error {
		return next(h.ctx, cmd)
	}
}

// DialHook 保留连接池的拨号行为，调用命令已携带本次核验的上下文。
func (inspectionHook) DialHook(next redis.DialHook) redis.DialHook {
	return next
}

// ProcessPipelineHook 保留连接初始化时使用的管道操作。
func (inspectionHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
