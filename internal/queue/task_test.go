package queue

import (
	"context"
	"encoding/json/v2"
	"errors"
	"testing"
	"time"

	"github.com/hibiken/asynq"
)

// TestTaskMatches 验证消息只含调度标识，且相同任务 ID 不能掩盖其他字段冲突。
func TestTaskMatches(t *testing.T) {
	task := Task{OutboxID: "a", DeliveryID: "b", Generation: 1}
	const body = `{"outbox_id":"a","delivery_id":"b","generation":1}`
	payload, err := json.Marshal(task)
	if err != nil || string(payload) != body {
		t.Fatalf("投递任务格式不符，得到 %s，错误 %v", payload, err)
	}
	for _, tc := range []struct {
		queue, id, kind, payload string
		match                    bool
	}{
		{"delivery", "a", "delivery:send:v1", body, true},
		{QueueName, "a", TaskType, `{"delivery_id":"b","generation":1,"outbox_id":"a"}`, true},
		{"other", "a", TaskType, body, false},
		{QueueName, "other", TaskType, body, false},
		{QueueName, "a", "other", body, false},
		{QueueName, "a", TaskType, `{"outbox_id":"c","delivery_id":"b","generation":1}`, false},
		{QueueName, "a", TaskType, `{"outbox_id":"a","delivery_id":"c","generation":1}`, false},
		{QueueName, "a", TaskType, `{"outbox_id":"a","delivery_id":"b","generation":2}`, false},
		{QueueName, "a", TaskType, `{"outbox_id":"a","delivery_id":"b","generation":1,"extra":true}`, false},
		{QueueName, "a", TaskType, `{"outbox_id":"a","delivery_id":"b","generation":2,"generation":1}`, false},
		{QueueName, "a", TaskType, `{`, false},
	} {
		info := &asynq.TaskInfo{Queue: tc.queue, ID: tc.id, Type: tc.kind, Payload: []byte(tc.payload)}
		if task.matches(info) != tc.match {
			t.Errorf("任务核验结果不符，测试用例 %+v", tc)
		}
	}
}

// TestEnqueueCanceled 验证取消后无需连接 Redis 即可终止发布并关闭客户端。
func TestEnqueueCanceled(t *testing.T) {
	client := NewClient(Config{Addr: "127.0.0.1:0"}, time.Second)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := client.Enqueue(ctx, Task{OutboxID: "a", DeliveryID: "b", Generation: 1})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("取消的入队请求返回 %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestClientIOTimeout 验证单次网络等待既受发布预算约束，也不会因延长总预算而阻塞停机。
func TestClientIOTimeout(t *testing.T) {
	for timeout, want := range map[time.Duration]time.Duration{
		2 * time.Second: 2 * time.Second,
		time.Minute:     5 * time.Second,
	} {
		client := NewClient(Config{Addr: "localhost:6379"}, timeout)
		opts := client.redis.Options()
		if opts.DialTimeout != want || opts.PoolTimeout != want || opts.ReadTimeout != want || opts.WriteTimeout != want {
			t.Errorf("总预算 %v 时单次网络等待应限制为 %v", timeout, want)
		}
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
