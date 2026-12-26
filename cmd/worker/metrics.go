package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// runMetrics 只暴露内部指标路由。监听失败时保留业务组件，收到停机信号后限时排空抓取请求。
func runMetrics(ctx context.Context, addr string, handler http.Handler, logger *slog.Logger) {
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		if ctx.Err() == nil {
			logger.Error("Worker 指标监听失败")
		}
		return
	}
	serveMetrics(ctx, listener, handler, logger)
}

// serveMetrics 接管监听器，关闭时等待正在进行的抓取完成。
func serveMetrics(ctx context.Context, listener net.Listener, handler http.Handler, logger *slog.Logger) {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", handler)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second}
	var err error
	done := make(chan error, 1)
	// Serve 持有监听器，退出结果由当前协程回收。
	go func() { done <- server.Serve(listener) }()
	logger.Info("Worker 指标开始监听", "addr", listener.Addr().String())
	select {
	case err = <-done:
	case <-ctx.Done():
		drain, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if shutdownErr := server.Shutdown(drain); shutdownErr != nil {
			logger.Warn("Worker 指标服务排空超时")
			_ = server.Close()
		}
		err = <-done
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("Worker 指标服务异常退出")
	}
}
