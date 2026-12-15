package envconfig

import "testing"

// TestValidRedisAddr 验证宿主机、容器网络、IPv4 和 IPv6 地址均可离线校验。
func TestValidRedisAddr(t *testing.T) {
	for _, addr := range []string{"localhost:6379", "redis:6379", "127.0.0.1:6379", "[::1]:6379"} {
		if !validRedisAddr(addr) {
			t.Errorf("合法 Redis 地址 %s 被拒绝", addr)
		}
	}
}
