package producer

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/nico-hua/hooklane/internal/queue"
)

// queueSample 为容量计算提供可控的队列水位和检查故障。
type queueSample struct {
	count int
	err   error
}

// TestRelayCanceledWhileBusy 验证同一实例已有批次时，等待轮询权的调用能按时退出。
func TestRelayCanceledWhileBusy(t *testing.T) {
	r := Relay{batch: make(chan struct{}, 1)}
	r.batch <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if n, err := r.RunOnce(ctx); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("等待中的批次未响应取消，实际 %d，错误 %v", n, err)
	}
}

// Pending 返回当前样本，不依赖真实时间。
func (s *queueSample) Pending(context.Context) (int, error) {
	return s.count, s.err
}

// Enqueue 防止容量检查意外发布任务。
func (s *queueSample) Enqueue(context.Context, queue.Task) error {
	return errors.New("容量检查不应入队")
}

// TestRelayWatermarks 验证容量取最小值、滞回区间、错误后的状态保留及日志去重。
func TestRelayWatermarks(t *testing.T) {
	var logs bytes.Buffer
	sample := &queueSample{}
	r := Relay{
		cfg:       Config{BatchSize: 5, PublishConcurrency: 3, QueueHighWatermark: 8, QueueLowWatermark: 4},
		publisher: sample, logger: slog.New(slog.NewTextHandler(&logs, nil)),
	}
	failure := errors.New("检查失败")
	for _, tc := range []struct {
		pending int
		err     error
		want    int
	}{
		{0, nil, 3}, {6, nil, 2}, {7, nil, 1}, {8, nil, 0}, {9, nil, 0},
		{0, failure, 0}, {0, failure, 0}, {5, nil, 0}, {4, nil, 3}, {5, nil, 3},
	} {
		sample.count, sample.err = tc.pending, tc.err
		if got, err := r.claimLimit(t.Context()); got != tc.want || err != tc.err {
			t.Fatalf("水位 %d 期望容量 %d，实际 %d，错误 %v", tc.pending, tc.want, got, err)
		}
	}
	for _, msg := range []string{"达到高水位", "降至低水位", "无法查询投递队列", "投递队列查询已恢复"} {
		if strings.Count(logs.String(), msg) != 1 {
			t.Fatalf("预期仅一次 %s，日志 %s", msg, logs.String())
		}
	}
	r.cfg.BatchSize = 1
	if limit, err := r.claimLimit(t.Context()); err != nil || limit != 1 {
		t.Fatalf("未遵守批次上限 %d %v", limit, err)
	}
}
