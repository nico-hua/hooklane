// Package queue 定义生产者和消费者共用的 Redis 配置与投递任务协议。
package queue

import (
	"encoding/json/v2"
	"errors"
)

// QueueName 是投递任务使用的 Asynq 队列。
const QueueName = "delivery"

// TaskType 标识投递任务及消息格式版本。
const TaskType = "delivery:send:v1"

// MaxRetries 限制领取执行权前的队列重试次数，入队和消费使用同一上限。
const MaxRetries = 3

// Task 标识一次投递调度，业务数据留在 PostgreSQL。
type Task struct {
	OutboxID   string `json:"outbox_id"`
	DeliveryID string `json:"delivery_id"`
	Generation int32  `json:"generation"`
}

// Encode 在入队前检查调度标识和代次，消息只包含定位投递所需的三个字段。
func (t Task) Encode() ([]byte, error) {
	if t.OutboxID == "" || t.DeliveryID == "" || t.Generation < 1 {
		return nil, errors.New("投递任务标识或代次无效")
	}
	payload, err := json.Marshal(t)
	if err != nil {
		return nil, errors.New("投递任务编码失败")
	}
	return payload, nil
}

// DecodeTask 为冲突核验和消费统一严格的 JSON 解码规则，标识与数据库关联由调用方核实。
func DecodeTask(payload []byte) (Task, error) {
	var task Task
	err := json.Unmarshal(payload, &task, json.RejectUnknownMembers(true))
	return task, err
}
