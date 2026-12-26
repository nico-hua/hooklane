package concurrency

import (
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// TestAcquireInvalid 验证缺少依赖、归属或有效额度时直接拒绝，不能落入共享空键或绕过限制。
func TestAcquireInvalid(t *testing.T) {
	// 不初始化连接池，非法参数必须在访问 Redis 之前被拒绝。
	client := new(redis.Client)
	valid := New(client, 5, 20*time.Second)
	for _, tc := range []struct {
		limiter       *Limiter
		org, endpoint string
		maximum       int32
	}{
		{nil, "org", "endpoint", 2},
		{New(nil, 5, time.Minute), "org", "endpoint", 2},
		{New(client, 0, time.Minute), "org", "endpoint", 2},
		{New(client, 5, time.Microsecond), "org", "endpoint", 2},
		{valid, "", "endpoint", 2},
		{valid, "org", "", 2},
		{valid, "org", "endpoint", 0},
		{valid, "org", "endpoint", -1},
	} {
		permit, err := tc.limiter.Acquire(t.Context(), tc.org, tc.endpoint, tc.maximum)
		if err != errUnavailable || permit.id != "" {
			t.Fatalf("无效配置获得许可或错误分类不符 %v", err)
		}
		if err := permit.Release(t.Context()); err != nil {
			t.Fatalf("空许可清理失败 %v", err)
		}
	}
}
