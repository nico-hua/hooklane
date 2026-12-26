package tracing

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

const testParent = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"

// TestLoadConfig 防止无效采样、端口和凭据进入导出器。
func TestLoadConfig(t *testing.T) {
	t.Setenv("OTEL_ENABLED", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_SAMPLE_RATIO", "")
	if cfg, err := LoadConfig(); err != nil || cfg != (Config{true, "tempo:4317", 1}) {
		t.Fatal("默认配置错误")
	}
	for _, v := range []string{"-0.01", "1.2", "Inf", "NaN", "bad"} {
		t.Setenv("OTEL_SAMPLE_RATIO", v)
		if _, err := LoadConfig(); err == nil {
			t.Fatalf("错误接受采样 %s", v)
		}
	}
	t.Setenv("OTEL_SAMPLE_RATIO", "0.1")
	for _, endpoint := range []string{"tempo", "bad@host:4317", ":4317", "tempo:0", "tempo:66000", "host:bad"} {
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", endpoint)
		if _, err := LoadConfig(); err == nil {
			t.Fatal("错误接受导出地址")
		}
	}
	t.Setenv("OTEL_ENABLED", "false")
	if cfg, err := LoadConfig(); err != nil || cfg.Enabled {
		t.Fatal("关闭时应跳过导出配置")
	}
	t.Setenv("OTEL_ENABLED", "invalid")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("错误接受追踪开关")
	}
}

// TestPropagation 验证序列化只包含标准字段，恢复时继承消费任务自己的生命周期。
func TestPropagation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	restored := Restore(ctx, testParent, "vendor=value")
	p, s := Inject(restored)
	if p != testParent || s != "vendor=value" || !trace.SpanContextFromContext(restored).IsRemote() {
		t.Fatal("W3C 上下文丢失")
	}
	if other, _ := Inject(Restore(restored, "bad", "vendor=other")); other != "" {
		t.Fatal("错误继承其他任务的上下文")
	}
	if a, b := Inject(Restore(ctx, testParent, "malformed")); a != testParent || b != "" {
		t.Fatal("非法 tracestate 影响有效父节点")
	}
	want, _ := ctx.Deadline()
	if got, ok := restored.Deadline(); !ok || !got.Equal(want) {
		t.Fatal("消费者期限丢失")
	}
	cancel()
	if restored.Err() != context.Canceled {
		t.Fatal("任务取消未传递")
	}
}

type retainedExporter struct{ tracetest.InMemoryExporter }

// Shutdown 测试时保留内存中的导出结果，便于检查停机前最后一批数据。
func (*retainedExporter) Shutdown(context.Context) error { return nil }

// TestSamplingAndFlush 验证根链路按比例采样，异步父级优先，停机时排空小批次。
func TestSamplingAndFlush(t *testing.T) {
	for _, ratio := range []float64{0, 1} {
		exporter := &retainedExporter{}
		tp := newProvider("hooklane-worker", ratio, exporter)
		tracer := tp.Tracer("test")
		_, root := tracer.Start(t.Context(), "root")
		if root.IsRecording() != (ratio == 1) {
			t.Fatal("根采样错误")
		}
		root.End()
		for _, flag := range []string{"00", "01"} {
			ctx := Restore(t.Context(), testParent[:len(testParent)-2]+flag, "")
			_, span := tracer.Start(ctx, "delivery.process")
			if span.IsRecording() != (flag == "01") {
				t.Fatal("未遵守父级采样决定")
			}
			span.End()
		}
		ctx, stop := context.WithCancel(t.Context())
		stop()
		Shutdown(ctx, tp, slog.New(slog.DiscardHandler))
		if got := exporter.GetSpans(); len(got) != 1+int(ratio) || !strings.Contains(fmt.Sprint(got[0].Resource), "hooklane-worker") {
			t.Fatal("停机未导出预期批次或服务名不正确")
		}
	}
}

// TestMiddlewareAndLogging 验证父子关联、路由模板、日志关联与原始输入隔离。
func TestMiddlewareAndLogging(t *testing.T) {
	previous := otel.GetTracerProvider()
	defer otel.SetTracerProvider(previous)
	exporter := tracetest.NewInMemoryExporter()
	tp := newProvider("hooklane-api", 1, exporter)
	otel.SetTracerProvider(tp)
	var logs bytes.Buffer
	logger := slog.New(WithTrace(slog.NewJSONHandler(&logs, nil))).With("component", "api").WithGroup("record")
	defer Shutdown(t.Context(), tp, logger)
	engine := gin.New()
	engine.Use(Middleware)
	// 模拟带有路径参数、查询和凭据的失败请求，只允许路由模板和响应状态进入追踪。
	engine.POST("/events/:id", func(c *gin.Context) {
		logger.InfoContext(c.Request.Context(), "测试关联")
		c.Status(http.StatusServiceUnavailable)
	})
	req := httptest.NewRequest(http.MethodPost, "/events/private-id?key=private-key", strings.NewReader("private-body"))
	req.Header.Set("Authorization", "Bearer private-token")
	req.Header.Set("Baggage", "user=private-value")
	req.Header.Set("Traceparent", testParent)
	req.Header.Add("Tracestate", "first=one")
	req.Header.Add("Tracestate", "second=two")
	engine.ServeHTTP(httptest.NewRecorder(), req)
	engine.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/private-path", nil))
	if err := tp.ForceFlush(t.Context()); err != nil {
		t.Fatal(err)
	}
	spans := exporter.GetSpans()
	if len(spans) != 2 || spans[0].Name != "POST /events/:id" || spans[1].Name != "GET unmatched" || spans[0].Parent.SpanID().String() != "b7ad6b7169203331" {
		t.Fatal("路由或父级提取失败")
	}
	sc := spans[0].SpanContext
	if sc.TraceState().String() != "first=one,second=two" {
		t.Fatal("多行 tracestate 未保持接收顺序")
	}
	if !strings.Contains(logs.String(), `"trace_id":"`+sc.TraceID().String()) || !strings.Contains(logs.String(), `"span_id":"`+sc.SpanID().String()) {
		t.Fatal("日志关联失败")
	}
	if strings.Contains(fmt.Sprint(spans, logs.String()), "private-") {
		t.Fatal("出现敏感请求信息")
	}
}

// TestOfflineExporter 验证不可达的本地端口不会阻塞请求，关闭时限时结束，禁用后不传播上游追踪。
func TestOfflineExporter(t *testing.T) {
	prev, eh := otel.GetTracerProvider(), otel.GetErrorHandler()
	defer otel.SetTracerProvider(prev)
	defer otel.SetErrorHandler(eh)
	logger := slog.New(slog.DiscardHandler)
	tp := Init(t.Context(), Config{true, "127.0.0.1:1", 1}, "hooklane-api", logger)
	if tp == nil {
		t.Fatal("离线时仍应完成初始化")
	}
	start := time.Now()
	_, span := Start(t.Context(), "event.create")
	span.End()
	Shutdown(t.Context(), tp, logger)
	if time.Since(start) > 4*time.Second {
		t.Fatal("导出未在预算内结束")
	}
	Shutdown(t.Context(), Init(t.Context(), Config{}, "hooklane-worker", logger), logger)
	ctx, span := Start(Restore(t.Context(), testParent, "test=value"), "off")
	defer span.End()
	if p, s := Inject(ctx); span.IsRecording() || p != "" || s != "" {
		t.Fatal("禁用时产生了追踪数据")
	}
}
