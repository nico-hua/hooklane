package dispatcher

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// eventRequest 构造带大整数的投递快照，防止请求组装时再次编码或丢失精度。
func eventRequest(url string) Request {
	return Request{
		EventID: "evt-1", DeliveryID: "delivery-1", EventType: "order.created",
		TargetURL: url, CreatedAt: time.Date(2026, 12, 13, 18, 0, 0, 0, time.FixedZone("CST", 8*3600)),
		Data: json.RawMessage(`{"order":9007199254740993}`),
	}
}

// localDispatcher 检查 TCP 拨号使用已核验的数字地址，把实际连接限定在本地测试服务。
func localDispatcher(t *testing.T, server *httptest.Server, timeout time.Duration) *Dispatcher {
	t.Helper()
	// 测试域名始终返回固定的公网地址，不访问外部解析器。
	lookup := func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	// 连接池中的每次新拨号都必须是 IP 字面量，禁止向域名或环境代理拨号。
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "93.184.216.34:80" && addr != "93.184.216.34:443" {
			return nil, errors.New("拨号地址与核验地址不符")
		}
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	d := newDispatcher(timeout, 4096, lookup, dial)
	t.Cleanup(d.CloseIdleConnections)
	return d
}

// TestSend 验证事件封装、状态分类、禁止重定向和无业务重试。
func TestSend(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	var calls atomic.Int32
	// 测试端点按路径返回不同的状态码，额外请求将被计数器捕获。
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.Host != "example.com" ||
			r.Header.Get("Content-Type") != "application/json" || r.UserAgent() != "Hooklane/1.0" ||
			r.Header.Get("X-Hooklane-Event-Id") != "evt-1" || r.Header.Get("X-Hooklane-Delivery-Id") != "delivery-1" ||
			r.Header.Get("X-Hooklane-Event-Type") != "order.created" {
			t.Error("HTTP 方法、目标主机或请求头有误")
		}
		var body map[string]json.RawMessage
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 4 ||
			string(body["id"]) != `"evt-1"` || string(body["event_type"]) != `"order.created"` ||
			string(body["created_at"]) != `"2026-12-13T10:00:00Z"` || string(body["data"]) != `{"order":9007199254740993}` {
			t.Error("事件信封字段或业务数据有误")
		}
		code, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/"))
		if err != nil {
			t.Error("请求了未知路径")
			return
		}
		if code == 302 {
			w.Header().Set("Location", "/200")
		}
		w.WriteHeader(code)
		if code != 204 {
			_, _ = io.WriteString(w, "ok")
		}
	}))
	defer server.Close()
	d := localDispatcher(t, server, 2*time.Second)
	for i, code := range []int{200, 201, 204, 302, 400, 429, 500, 600, 101} {
		result := d.Send(t.Context(), eventRequest("http://example.com/"+strconv.Itoa(code)))
		kind, body := "", "ok"
		switch {
		case code >= 300:
			kind = "http_status"
		case code == 101:
			kind, body = "http_status", ""
		case code == 204:
			body = ""
		}
		if result.StatusCode != code || result.Uncertain || result.ErrorKind != kind || result.Body != body ||
			result.Duration <= 0 || calls.Load() != int32(i+1) {
			t.Fatalf("HTTP %d 分类、摘要或请求次数错误", code)
		}
	}
}

// TestTLS 保证连接已核验的 IP 时按原域名验证证书，错误域名不能通过校验。
func TestTLS(t *testing.T) {
	// 测试证书覆盖 example.com，服务器应收到对应的 SNI。
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS.ServerName != "example.com" {
			t.Error("未保留原始 HTTPS 域名")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	d := localDispatcher(t, server, 2*time.Second)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	d.client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots}
	if d.Send(t.Context(), eventRequest("https://example.com/")).StatusCode != 204 {
		t.Fatal("原域名的有效证书被拒绝")
	}
	if d.Send(t.Context(), eventRequest("https://wrong.test/")).ErrorKind != "connection_failed" {
		t.Fatal("错误域名的证书未被拒绝")
	}
}

// TestBlockedTargets 验证非公网地址、域名混合解析和非法协议均在实际拨号前被拒绝。
func TestBlockedTargets(t *testing.T) {
	// 混合解析即使首个地址是公网地址，也不允许发送。
	lookup := func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("::ffff:10.0.0.1")}, nil
	}
	// 不访问测试清单中的目标。
	dial := func(context.Context, string, string) (net.Conn, error) {
		t.Error("被拒绝的目标仍然触发拨号")
		return nil, errBlocked
	}
	d := newDispatcher(time.Second, 4096, lookup, dial)
	defer d.CloseIdleConnections()
	for _, raw := range []string{
		"ftp://93.184.216.34", "http://user@93.184.216.34", "http://93.184.216.34/#", "https://mixed.test",
		"http://localhost", "http://127.0.0.1", "http://10.0.0.8", "https://172.16.0.1", "http://192.168.1.1",
		"http://169.254.169.254", "http://100.100.100.200", "http://168.63.129.16", "http://0.0.0.0", "http://0.1.2.3",
		"http://192.0.2.1", "http://198.18.0.1", "http://203.0.113.2", "http://224.0.0.1", "http://240.0.0.1",
		"http://[::1]", "http://[::]", "http://[::ffff:127.0.0.1]", "http://[fd00:ec2::254]", "http://[fe80::1]",
		"http://[2001:db8::1]", "http://[2002::1]", "http://[64:ff9b::7f00:1]", "http://[2606:4700::1%25zone]",
	} {
		result := d.Send(t.Context(), eventRequest(raw))
		if result.ErrorKind != "blocked_target" || result.Uncertain || result.StatusCode != 0 {
			t.Errorf("未拒绝测试目标 %s", raw)
		}
	}
	for _, ip := range []string{"93.184.216.34", "::ffff:93.184.216.34", "2606:4700:4700::1111"} {
		if !publicIP(netip.MustParseAddr(ip)) {
			t.Errorf("合法公网地址 %s 被拒绝", ip)
		}
	}
}

// TestRecheckDNS 验证同一域名每次重新核验，已有空闲连接时也不会跳过核验或二次解析拨号。
func TestRecheckDNS(t *testing.T) {
	// 仅允许首次投递到达测试端点。
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	d := localDispatcher(t, server, 2*time.Second)
	var lookups int
	// 模拟第一次解析后地址立即变更。
	d.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		lookups++
		if lookups == 1 {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	req := eventRequest("http://example.com/hook")
	if d.Send(t.Context(), req).StatusCode != 204 || lookups != 1 {
		t.Fatal("首次拨号未使用唯一一次解析核验的地址")
	}
	if d.Send(t.Context(), req).ErrorKind != "blocked_target" || lookups != 2 {
		t.Fatal("请求复用连接前未重新检查地址")
	}
}

// TestSendTimeout 验证请求发出后等待状态码超时的结果不确定，连接未建立则是明确失败。
func TestSendTimeout(t *testing.T) {
	// 读完请求后等待客户端超时，避免通过固定延时推测请求进度。
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer server.Close()
	d := localDispatcher(t, server, 300*time.Millisecond)
	req := eventRequest("http://example.com")
	result := d.Send(t.Context(), req)
	if result.ErrorKind != "timeout" || !result.Uncertain || result.StatusCode != 0 {
		t.Fatal("等待响应头超时未标记未知结果")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if d.Send(ctx, req).ErrorKind != "canceled" {
		t.Fatal("未响应调用方取消")
	}
	server.Close()
	result = d.Send(t.Context(), req)
	if result.ErrorKind != "connection_failed" || result.Uncertain {
		t.Fatal("连接已关闭的测试服务未标记明确失败")
	}
}

// TestSummarize 验证超长、敏感和非法文本不会进入持久化摘要，读取量最多超出上限一个探测字节。
func TestSummarize(t *testing.T) {
	for _, raw := range []string{`{"ok":true,"token":"sensitive"}`, "Bearer sensitive", "ok\x00", "任意响应内容"} {
		if summarize(strings.NewReader(raw), 4096) != "[redacted]" {
			t.Fatal("未知响应泄露到摘要")
		}
	}
	for _, n := range []int{0, 2, 8, 4096} {
		reader := strings.NewReader(strings.Repeat("a", 9000))
		got := summarize(reader, n)
		const marker = "[truncated]"
		if reader.Len() < 9000-n-1 || got != marker[:min(n, len(marker))] {
			t.Errorf("摘要或读取长度没有遵循 %d 字节上限", n)
		}
	}
}
