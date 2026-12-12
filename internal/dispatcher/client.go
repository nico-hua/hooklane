package dispatcher

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"time"
)

type addressKey struct{}

// New 创建进程共享的投递客户端，使用严格 DNS 解析，调用方在停止投递后释放空闲连接。
func New(timeout time.Duration, maxBytes int) *Dispatcher {
	resolver := &net.Resolver{PreferGo: true, StrictErrors: true}
	dialer := &net.Dialer{Timeout: min(timeout, 3*time.Second), KeepAlive: 30 * time.Second}
	return newDispatcher(timeout, maxBytes, resolver.LookupNetIP, dialer.DialContext)
}

// newDispatcher 注入解析与拨号依赖。仅替换 TCP 目的地址，保留原始主机名、TLS 证书校验和连接池隔离。
func newDispatcher(timeout time.Duration, maxBytes int,
	lookup func(context.Context, string, string) ([]netip.Addr, error),
	dial func(context.Context, string, string) (net.Conn, error),
) *Dispatcher {
	transport := &http.Transport{
		Proxy: nil,
		// 禁用环境代理，拨号时只使用本次已核验的 IP，不再进行域名解析。
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			ip, ok := ctx.Value(addressKey{}).(netip.Addr)
			_, port, err := net.SplitHostPort(addr)
			if !ok || err != nil {
				return nil, errBlocked
			}
			return dial(ctx, network, net.JoinHostPort(ip.String(), port))
		},
		TLSHandshakeTimeout:    min(timeout, 5*time.Second),
		MaxIdleConns:           100,
		MaxIdleConnsPerHost:    10,
		MaxConnsPerHost:        32,
		IdleConnTimeout:        60 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		DisableCompression:     true,
	}
	client := &http.Client{
		Transport: transport,
		// 返回原始 3xx 状态码，绝不向跳转地址发送事件。
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Dispatcher{client: client, lookup: lookup, timeout: timeout, maxBytes: maxBytes}
}

// CloseIdleConnections 在所有在途请求排空后关闭 HTTP 连接池中的空闲连接。
func (d *Dispatcher) CloseIdleConnections() {
	d.client.CloseIdleConnections()
}
