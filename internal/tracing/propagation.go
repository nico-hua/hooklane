package tracing

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// Inject 仅将 W3C 追踪字段交给 Outbox，不传播请求头、取消信号或业务上下文。
func Inject(ctx context.Context) (parent, state string) {
	if _, disabled := otel.GetTracerProvider().(noop.TracerProvider); disabled {
		return "", ""
	}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	return carrier.Get("traceparent"), carrier.Get("tracestate")
}

// Restore 只替换父 Span，保留当前任务的期限及取消能力。无效或历史记录独立起链，避免串到同批其他任务。
func Restore(ctx context.Context, parent, state string) context.Context {
	ctx = trace.ContextWithSpanContext(ctx, trace.SpanContext{})
	if _, disabled := otel.GetTracerProvider().(noop.TracerProvider); disabled || parent == "" || len(parent) > 512 {
		return ctx
	}
	if len(state) > 512 {
		state = ""
	}
	return propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": parent, "tracestate": state})
}

// Link 将原始任务关联到当前操作，保留人工重放请求自身的父子关系。
func Link(ctx context.Context, parent, state string) {
	sc := trace.SpanContextFromContext(Restore(ctx, parent, state))
	if sc.IsValid() {
		trace.SpanFromContext(ctx).AddLink(trace.Link{SpanContext: sc})
	}
}
