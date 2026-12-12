package consumer

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/queue"
)

// TestParseTask 验证类型、任务 ID、严格 JSON、两个 UUID 和调度代次，任何非法输入都不应重试。
func TestParseTask(t *testing.T) {
	const outbox = "c2c86541-8cd1-4c8f-8958-8e2c96d471a8"
	const delivery = "a38f8f88-b1e1-492c-85cb-09aeeee3f80f"
	const body = `{"outbox_id":"` + outbox + `","delivery_id":"` + delivery + `","generation":2}`
	oid, did, n, err := parseTask(asynq.NewTask(queue.TaskType, []byte(body)), outbox)
	if err != nil || oid.String() != outbox || did.String() != delivery || n != 2 {
		t.Fatalf("有效任务解析失败：%v", err)
	}
	for _, tc := range []struct{ kind, id, raw string }{
		{queue.TaskType + "x", outbox, body},
		{queue.TaskType, "", body},
		{queue.TaskType, delivery, body},
		{queue.TaskType, outbox, "{"},
		{queue.TaskType, outbox, body + "{}"},
		{queue.TaskType, "invalid", strings.Replace(body, outbox, "invalid", 1)},
		{queue.TaskType, outbox, strings.Replace(body, delivery, "00000000-0000-0000-0000-000000000000", 1)},
		{queue.TaskType, outbox, strings.Replace(body, delivery, strings.ReplaceAll(delivery, "-", "_"), 1)},
		{queue.TaskType, outbox, strings.Replace(body, ":2}", ":0}", 1)},
		{queue.TaskType, outbox, strings.Replace(body, ":2}", ":2147483648}", 1)},
		{queue.TaskType, outbox, strings.Replace(body, ":2}", `:2,"generation":1}`, 1)},
		{queue.TaskType, outbox, strings.Replace(body, ":2}", `:2,"secret":"sensitive"}`, 1)},
	} {
		_, _, _, err := parseTask(asynq.NewTask(tc.kind, []byte(tc.raw)), tc.id)
		if !errors.Is(err, asynq.SkipRetry) || strings.Contains(err.Error(), "sensitive") {
			t.Errorf("应拒绝异常任务且不回显载荷，实际错误 %v", err)
		}
	}
}

// TestMissingExecutor 验证即使已经有投递服务也不能装配空执行器。
func TestMissingExecutor(t *testing.T) {
	if _, err := NewHandler(eventdeliveries.NewService(nil), nil, 30*time.Second, 15*time.Second, slog.Default()); err == nil {
		t.Fatal("缺少执行器时必须拒绝构造 Handler")
	}
}
