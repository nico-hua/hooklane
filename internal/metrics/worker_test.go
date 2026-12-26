package metrics

import (
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestWorkerMetrics 并发模拟业务结果，验证独立注册、计数拆分和直方图采样。
func TestWorkerMetrics(t *testing.T) {
	m := NewWorker()
	other := NewWorker()
	var wg sync.WaitGroup
	for range 24 {
		// 一次投递经历延期、失败重试，最后成功，首次等待只记录一次。
		wg.Go(func() {
			m.StartTask()
			defer m.EndTask()
			m.DeferDelivery("rate_limited")
			m.ObserveFirstAttempt(2 * time.Second)
			m.FinishAttempt("failed")
			m.ObserveDeliveryHTTP(time.Second)
			m.ScheduleRetry()
			m.FinishAttempt("succeeded")
			m.ObserveDeliveryHTTP(time.Second)
			m.FinishDelivery("succeeded")
		})
	}
	wg.Wait()
	m.SetPaused(true)
	m.SetPaused(false)
	m.SampleBacklog(7, 22)
	m.SamplePending(3)
	m.FinishAttempt("unknown")
	m.FinishDelivery("dead_letter")
	m.Recover("processing")
	m.CircuitOpened()
	m.Publish(false)
	// 试运行只记录耗时，下一轮已提交两批后失败，删除数保留且失败只计一轮。
	m.CleanupFinished(250*time.Millisecond, false)
	m.CleanupDeleted(7)
	m.CleanupDeleted(3)
	m.CleanupFinished(1250*time.Millisecond, true)
	// 使用抓取格式同时验证标签、单位和注册名称。
	check := func(w *Worker, lines ...string) {
		t.Helper()
		r := httptest.NewRecorder()
		w.Handler().ServeHTTP(r, httptest.NewRequest("GET", "/metrics", nil))
		if r.Code != 200 {
			t.Fatalf("抓取失败 %d", r.Code)
		}
		for _, want := range lines {
			if !strings.Contains(r.Body.String(), "\nhooklane_"+want+"\n") {
				t.Errorf("缺少 %s", want)
			}
		}
	}
	check(m, "worker_active 0", "outbox_ready 7", "outbox_oldest_due_age_seconds 22", "queue_pending 3",
		"relay_paused 0", "backpressure_total 1", "retries_total 24", "dead_letters_total 1", "circuit_open_total 1",
		`outbox_publish_total{result="failure"} 1`, `recoveries_total{type="processing"} 1`,
		`delivery_deferred_total{reason="rate_limited"} 24`, `delivery_attempts_total{result="failed"} 24`,
		`delivery_attempts_total{result="unknown"} 1`, `deliveries_total{result="succeeded"} 24`,
		`deliveries_total{result="dead_letter"} 1`, "delivery_first_attempt_delay_seconds_count 24",
		"delivery_first_attempt_delay_seconds_sum 48", "delivery_duration_seconds_count 48",
		"outbox_cleanup_deleted_total 10", "outbox_cleanup_errors_total 1",
		"outbox_cleanup_duration_seconds_count 2", "outbox_cleanup_duration_seconds_sum 1.5",
		`outbox_cleanup_duration_seconds_bucket{le="1"} 1`)
	check(other, "worker_active 0", "backpressure_total 0", "retries_total 0", "delivery_duration_seconds_count 0",
		"outbox_cleanup_deleted_total 0", "outbox_cleanup_errors_total 0", "outbox_cleanup_duration_seconds_count 0")
}
