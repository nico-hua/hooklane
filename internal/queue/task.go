// Package queue 负责投递任务的发布与消费，消息中仅携带调度标识。
package queue

import (
	"encoding/json/v2"

	"github.com/hibiken/asynq"
)

// QueueName 是投递任务使用的 Asynq 队列。
const QueueName = "delivery"

// TaskType 标识投递任务及消息格式版本。
const TaskType = "delivery:send:v1"

// maxRetries 仅限制领取前基础设施故障的队列重试，不代表 HTTP 投递次数。
const maxRetries = 3

// Task 标识一次投递调度，业务数据留在 PostgreSQL。
type Task struct {
	OutboxID   string `json:"outbox_id"`
	DeliveryID string `json:"delivery_id"`
	Generation int32  `json:"generation"`
}

// matches 只接受队列、标识、类型和全部消息字段都一致的任务，允许 JSON 字段顺序不同。
func (t Task) matches(info *asynq.TaskInfo) bool {
	if info == nil || info.Queue != QueueName || info.ID != t.OutboxID || info.Type != TaskType {
		return false
	}
	var existing Task
	return json.Unmarshal(info.Payload, &existing, json.RejectUnknownMembers(true)) == nil && existing == t
}
