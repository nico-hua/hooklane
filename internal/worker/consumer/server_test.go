package consumer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/nico-hua/hooklane/internal/queue"
)

// TestServerDispatch 验证只有协议指定的任务会进入处理器，停机后不再分派任务。
func TestServerDispatch(t *testing.T) {
	calls := 0
	retryable := errors.New("领取暂时失败")
	// 直接调用分派入口，模拟领取前故障，无需启动 Redis 消费循环。
	handler := asynq.HandlerFunc(func(context.Context, *asynq.Task) error {
		calls++
		return retryable
	})
	server, err := NewServer(queue.Config{}, 1, time.Second, handler)
	if err != nil {
		t.Fatal(err)
	}
	task := asynq.NewTask(queue.TaskType, nil)
	if err := server.dispatch(t.Context(), task); !errors.Is(err, retryable) || errors.Is(err, asynq.SkipRetry) {
		t.Errorf("领取前故障应允许重试，得到 %v", err)
	}
	unknown := asynq.NewTask(queue.TaskType+":other", nil)
	if err := server.dispatch(t.Context(), unknown); !errors.Is(err, asynq.SkipRetry) {
		t.Errorf("未知类型应跳过重试，得到 %v", err)
	}
	server.Shutdown()
	if err := server.dispatch(t.Context(), task); !errors.Is(err, context.Canceled) {
		t.Errorf("关闭后仍在分派任务，得到 %v", err)
	}
	if calls != 1 {
		t.Errorf("处理器应只执行一次，实际 %d 次", calls)
	}
}

// TestRetryDelay 验证消费者的退避上限也适用于历史任务中过大的重试计数。
func TestRetryDelay(t *testing.T) {
	for n, seconds := range []time.Duration{1, 2, 4, 8, 8} {
		if got := retryDelay(n, nil, nil); got != seconds*time.Second {
			t.Errorf("重试计数 %d 的等待时间为 %v，预期 %v", n, got, seconds*time.Second)
		}
	}
}
