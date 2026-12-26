package producer

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/nico-hua/hooklane/internal/outbox/repo"
	"github.com/nico-hua/hooklane/internal/queue"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestRelayConfig 检查生效的调度上限及发布和回写之间的时间预算。
func TestRelayConfig(t *testing.T) {
	cfg := Config{time.Second, 50, 30 * time.Second, 5, 3 * time.Second, 200, 100}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Config{
		{0, 50, time.Minute, 5, time.Second, 200, 100},
		{time.Second, 0, time.Minute, 5, time.Second, 200, 100},
		{time.Second, 501, time.Minute, 5, time.Second, 200, 100},
		{time.Second, 50, time.Minute, 0, time.Second, 200, 100},
		{time.Second, 50, time.Minute, 129, time.Second, 200, 100},
		{time.Second, 50, time.Minute, 5, 0, 200, 100},
		{time.Second, 50, 5 * time.Second, 5, 3 * time.Second, 200, 100},
		{time.Second, 50, 25 * time.Hour, 5, time.Second, 200, 100},
		{time.Second, 50, time.Minute, 5, time.Second, 0, 0},
		{time.Second, 50, time.Minute, 5, time.Second, 2, 2},
		{time.Second, 50, time.Minute, 5, time.Second, 2, -1},
	} {
		if bad.Validate() == nil {
			t.Errorf("未拒绝非法配置 %+v", bad)
		}
	}
}

// TestRetryDelay 检查指数退避的抖动区间，最大尝试次数也不能使位移溢出。
func TestRetryDelay(t *testing.T) {
	for _, tc := range []struct {
		attempt   int32
		low, high time.Duration
	}{
		{1, time.Second, 1500 * time.Millisecond},
		{2, 2 * time.Second, 3 * time.Second},
		{6, 32 * time.Second, 48 * time.Second},
		{7, 45 * time.Second, time.Minute},
		{math.MaxInt32, 45 * time.Second, time.Minute},
	} {
		for range 100 {
			if delay := retryDelay(tc.attempt); delay < tc.low || delay >= tc.high {
				t.Fatalf("第 %d 次退避超出范围 %v", tc.attempt, delay)
			}
		}
	}
}

// TestFailureReason 限制日志与数据库可见的错误文本，防止暴露依赖返回的凭据。
func TestFailureReason(t *testing.T) {
	for err, want := range map[error]string{
		errors.New("redis://secret@host"): "enqueue_failed",
		context.DeadlineExceeded:          "enqueue_timeout",
		context.Canceled:                  "enqueue_canceled",
		ErrTaskConflict:                   "task_id_conflict",
	} {
		if got := failureReason(err); got != want {
			t.Errorf("错误分类应为 %q，得到 %q", want, got)
		}
	}
}

// TestConcurrentPublishTraces 验证并行发布的任务各自继承原始 Trace，恢复上下文后仍能响应 Worker 取消。
func TestConcurrentPublishTraces(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	defer otel.SetTracerProvider(previous)
	// 注册表只在本测试生效，退出前回收所有资源。
	defer func() {
		if err := provider.Shutdown(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	client := NewClient(queue.Config{Addr: "127.0.0.1:0"}, time.Second)
	relay := Relay{cfg: Config{PublishTimeout: time.Second}, publisher: client, logger: slog.New(slog.DiscardHandler)}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	parents := map[string]string{
		"11111111111111111111111111111111": "aaaaaaaaaaaaaaaa",
		"22222222222222222222222222222222": "bbbbbbbbbbbbbbbb",
	}
	var wg sync.WaitGroup
	for id, parent := range parents {
		row := repo.ClaimOutboxEventsRow{TraceParent: "00-" + id + "-" + parent + "-01", Generation: 1}
		// 提前取消可在不连接队列和数据库的情况下验证两个并行发布上下文。
		wg.Go(func() {
			if err := relay.publish(ctx, row); !errors.Is(err, context.Canceled) {
				t.Errorf("未保留发布取消信号：%v", err)
			}
		})
	}
	wg.Wait()
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	publish, enqueue := map[string]string{}, map[string]string{}
	for _, span := range recorder.Ended() {
		id := span.SpanContext().TraceID().String()
		switch span.Name() {
		case "outbox.publish":
			if span.Parent().SpanID().String() != parents[id] {
				t.Fatal("发布任务继承了错误的父节点")
			}
			publish[id] = span.SpanContext().SpanID().String()
		case "asynq.enqueue":
			enqueue[id] = span.Parent().SpanID().String()
		}
	}
	for id := range parents {
		if publish[id] == "" || publish[id] != enqueue[id] {
			t.Fatalf("Trace %s 的发布和入队未正确关联", id)
		}
	}
}
