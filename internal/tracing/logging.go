package tracing

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/otel/trace"
)

type logHandler struct {
	slog.Handler
}

// WithTrace 将追踪关联加在日志处理层，调用方通过 InfoContext 等方法传入业务上下文。
func WithTrace(handler slog.Handler) slog.Handler {
	return logHandler{handler}
}

// Handle 只附加有效的追踪标识，不记录 tracestate 或原始请求。
func (h logHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs 为携带固定业务字段的子日志保留追踪处理器。
func (h logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return logHandler{h.Handler.WithAttrs(attrs)}
}

// WithGroup 在日志分组后继续从每次调用的上下文取关联字段。
func (h logHandler) WithGroup(name string) slog.Handler {
	return logHandler{h.Handler.WithGroup(name)}
}
