package ratelimit

import "testing"

// TestAllowDisabledAndInvalid 不建立 Redis 连接也能通过关闭限流的端点，配置异常或缺少客户端时禁止放行。
func TestAllowDisabledAndInvalid(t *testing.T) {
	limiter := New(nil)
	for _, tc := range []struct {
		rate, burst int32
		allowed     bool
	}{
		{0, 0, true}, {1, 0, false}, {0, 2, false}, {-1, 1, false}, {1, 10001, false}, {1, 2, false},
	} {
		ok, wait, err := limiter.Allow(t.Context(), "endpoint", tc.rate, tc.burst)
		if ok != tc.allowed || wait != 0 || (err == nil) != tc.allowed {
			t.Fatalf("参数 %+v 的放行结果不符，允许 %v，等待 %v，错误 %v", tc, ok, wait, err)
		}
	}
}
