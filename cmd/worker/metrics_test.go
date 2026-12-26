package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nico-hua/hooklane/internal/metrics"
)

// drainListener 通过监听器关闭信号确认服务已停止接收新请求。
type drainListener struct {
	net.Listener
	closed chan struct{}
}

// Close 由 HTTP 服务在开始排空时调用。
func (l *drainListener) Close() error {
	err := l.Listener.Close()
	close(l.closed)
	return err
}

// TestWorkerMetricsShutdown 用真实连接确认取消后仍能完成在途抓取，且其他路径不可访问。
func TestWorkerMetricsShutdown(t *testing.T) {
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &drainListener{raw, make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	m := metrics.NewWorker()
	m.StartTask()
	// 暂停抓取，直到测试确认 HTTP 服务开始排空。
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-release:
			m.Handler().ServeHTTP(w, r)
		case <-r.Context().Done():
		}
	})
	// 将生命周期交给测试，退出前等待监听协程结束。
	go func() {
		defer close(done)
		serveMetrics(ctx, l, h, slog.New(slog.DiscardHandler))
	}()
	client := http.Client{Timeout: 7 * time.Second}
	defer client.CloseIdleConnections()
	url := "http://" + raw.Addr().String()
	resp, err := client.Get(url + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("额外路径返回 %d", resp.StatusCode)
	}
	result := make(chan bool, 1)
	// 请求应一直保持到释放处理器后才返回完整的 Prometheus 响应。
	go func() {
		r, e := client.Get(url + "/metrics")
		if e != nil {
			result <- false
			return
		}
		defer r.Body.Close()
		body, e := io.ReadAll(r.Body)
		result <- e == nil && r.StatusCode == 200 && strings.Contains(string(body), "hooklane_worker_active 1\n")
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("未开始抓取")
	}
	cancel()
	select {
	case <-l.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("监听器未关闭")
	}
	close(release)
	if !<-result {
		t.Fatal("在途抓取未完整返回")
	}
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("监控服务未退出")
	}
}
