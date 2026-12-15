package eventdeliveries

import (
	"math"
	"testing"
	"time"

	"github.com/nico-hua/hooklane/internal/delivery_attempts"
)

// TestRetryDecision 校验明确的 HTTP 结果、网络异常和确定性错误，未知尝试只按失败原因重试。
func TestRetryDecision(t *testing.T) {
	policy := DefaultRetryPolicy()
	for _, tc := range []struct {
		status       string
		code         int
		reason, want string
	}{
		{"succeeded", 200, "", "succeeded"},
		{"succeeded", 299, "", "succeeded"},
		{"failed", 302, "http_status", "dead_letter"},
		{"failed", 400, "http_status", "dead_letter"},
		{"failed", 408, "http_status", "retry_scheduled"},
		{"failed", 409, "http_status", "dead_letter"},
		{"failed", 429, "http_status", "retry_scheduled"},
		{"failed", 499, "http_status", "dead_letter"},
		{"failed", 500, "http_status", "retry_scheduled"},
		{"failed", 503, "http_status", "retry_scheduled"},
		{"failed", 599, "http_status", "retry_scheduled"},
		{"failed", 0, "timeout", "retry_scheduled"},
		{"unknown", 0, "timeout", "retry_scheduled"},
		{"failed", 0, "connection_failed", "retry_scheduled"},
		{"unknown", 0, "connection_lost", "retry_scheduled"},
		{"failed", 0, "blocked_target", "dead_letter"},
		{"failed", 0, "signing_secret_unavailable", "dead_letter"},
		{"failed", 0, "invalid_event", "dead_letter"},
		{"failed", 0, "invalid_response", "dead_letter"},
		{"unknown", 0, "other", "dead_letter"},
		{"unknown", 0, "canceled", "dead_letter"},
	} {
		result := deliveryattempts.Result{Status: tc.status, HTTPStatusCode: tc.code, ErrorMessage: tc.reason}
		if IsTargetFailure(result) != (tc.want == "retry_scheduled") {
			t.Errorf("目标故障分类错误 %+v", tc)
		}
		got, delay := policy.next(result, 0)
		if got != tc.want || (tc.want == "retry_scheduled" && (delay < 5*time.Second || delay > 10*time.Second)) ||
			(tc.want != "retry_scheduled" && delay != 0) {
			t.Errorf("尝试 %+v 的后续状态或延迟错误，得到 %s、%s", tc, got, delay)
		}
	}
}

// TestRetryBudget 首次投递不占预算，五次排期耗尽、零预算和显式禁用均不再安排下一次尝试。
func TestRetryBudget(t *testing.T) {
	policy := DefaultRetryPolicy()
	failure := deliveryattempts.Result{Status: "failed", HTTPStatusCode: 503}
	for i := int32(0); i < 5; i++ {
		if status, _ := policy.next(failure, i); status != "retry_scheduled" {
			t.Fatalf("第 %d 次重试未安排", i+1)
		}
	}
	if status, delay := policy.next(failure, 5); status != "dead_letter" || delay != 0 {
		t.Fatal("预算耗尽后仍重试")
	}
	if status, _ := policy.next(deliveryattempts.Result{Status: "succeeded", HTTPStatusCode: 200}, 5); status != "succeeded" {
		t.Fatal("最后一次成功被误判为耗尽")
	}
	policy.Enabled = false
	if status, _ := policy.next(failure, 0); status != "dead_letter" {
		t.Fatal("关闭重试后仍排期")
	}
	policy.Enabled = true
	policy.MaxRetries = 0
	if status, _ := policy.next(failure, 0); status != "dead_letter" {
		t.Fatal("零预算仍排期")
	}
}

// TestEqualJitter 用可控随机边界验证截顶发生在抖动之前，超大代次和最长时长均不发生溢出。
func TestEqualJitter(t *testing.T) {
	// 分别固定返回随机范围的首尾，防止概率性断言掩盖边界错误。
	first := func(int64) int64 { return 0 }
	// 上界由随机函数的排他上限减一得到。
	last := func(n int64) int64 { return n - 1 }
	p := DefaultRetryPolicy()
	p.MaxDelay = 35 * time.Second
	for _, tc := range []struct {
		number int32
		bound  time.Duration
	}{
		{1, 10 * time.Second}, {2, 20 * time.Second}, {3, 35 * time.Second}, {math.MaxInt32, 35 * time.Second},
	} {
		if lo, hi := p.delay(tc.number, first), p.delay(tc.number, last); lo != tc.bound/2 || hi != tc.bound {
			t.Errorf("重试 %d 的范围错误 %s 到 %s", tc.number, lo, hi)
		}
	}
	p.BaseDelay = time.Millisecond + 1
	if lo, hi := p.delay(1, first), p.delay(1, last); lo != 501*time.Microsecond || hi != time.Millisecond {
		t.Fatalf("非整微秒延迟必须向范围内取整，实际 %s 到 %s", lo, hi)
	}
	p.MaxDelay = math.MaxInt64
	if lo, hi := p.delay(math.MaxInt32, first), p.delay(math.MaxInt32, last); lo < p.MaxDelay/2 || hi != p.MaxDelay.Truncate(time.Microsecond) {
		t.Fatalf("超长延迟的抖动范围错误 %s 到 %s", lo, hi)
	}
}
