//go:build integration

package dispatcher

import (
	"context"
	"net"
	"time"
)

// NewForTest 仅供集成测试把已通过安全核验的目标定向到本地测试服务器，生产构建不包含该入口。
func NewForTest(timeout time.Duration, maxBytes int, addr string) *Dispatcher {
	var dialer net.Dialer
	// 测试仍保留地址校验、请求组装和完整的 HTTP 协议处理。
	return newDispatcher(timeout, maxBytes, net.DefaultResolver.LookupNetIP, func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, addr)
	})
}
