package queue

import "testing"

// TestTaskPayload 验证投递消息只含三个调度字段，编解码前后的标识和代次一致。
func TestTaskPayload(t *testing.T) {
	task := Task{OutboxID: "a", DeliveryID: "b", Generation: 1}
	const body = `{"outbox_id":"a","delivery_id":"b","generation":1}`
	payload, err := task.Encode()
	if err != nil || string(payload) != body {
		t.Fatalf("投递任务格式不符，得到 %s，错误 %v", payload, err)
	}
	got, err := DecodeTask(payload)
	if err != nil || got != task {
		t.Fatalf("投递任务解码不符，得到 %+v，错误 %v", got, err)
	}
}

// TestTaskEncodeInvalid 验证缺少任一调度标识或代次非法时不能生成入队消息。
func TestTaskEncodeInvalid(t *testing.T) {
	for _, task := range []Task{
		{DeliveryID: "b", Generation: 1},
		{OutboxID: "a", Generation: 1},
		{OutboxID: "a", DeliveryID: "b", Generation: 0},
	} {
		if _, err := task.Encode(); err == nil {
			t.Errorf("未拒绝无效任务 %+v", task)
		}
	}
}
