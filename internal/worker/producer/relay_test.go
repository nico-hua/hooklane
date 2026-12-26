package producer

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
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
