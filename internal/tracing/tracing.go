// Package tracing 提供进程级链路追踪、跨 Outbox 传播和日志关联。
package tracing

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/nico-hua/hooklane/internal/common/envconfig"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// Config 只配置链路导出。业务指标继续使用独立的 Prometheus 注册表。
type Config struct {
	Enabled     bool
	Endpoint    string
	SampleRatio float64
}

// LoadConfig 校验采样比例和内部 OTLP 地址，不解析 DNS，不依赖 Tempo 在线。
func LoadConfig() (Config, error) {
	enabled, err := strconv.ParseBool(envconfig.Or("OTEL_ENABLED", "true"))
	if err != nil {
		return Config{}, errors.New("OTEL_ENABLED 必须为布尔值")
	}
	if !enabled {
		return Config{}, nil
	}
	ratio, err := strconv.ParseFloat(envconfig.Or("OTEL_SAMPLE_RATIO", "1.0"), 64)
	if err != nil || math.IsNaN(ratio) || ratio < 0 || ratio > 1 {
		return Config{}, errors.New("OTEL_SAMPLE_RATIO 必须在 0 到 1 之间")
	}
	endpoint := envconfig.Or("OTEL_EXPORTER_OTLP_ENDPOINT", "tempo:4317")
	host, port, err := net.SplitHostPort(endpoint)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host == "" || strings.ContainsAny(host, "/@?# \t\n\r") || portErr != nil || n == 0 {
		return Config{}, errors.New("OTEL_EXPORTER_OTLP_ENDPOINT 必须为内部主机名或 IP 加端口")
	}
	return Config{Enabled: true, Endpoint: endpoint, SampleRatio: ratio}, nil
}

// Init 每个进程启动时设置一次。批处理器使用有界非阻塞队列，导出故障只影响追踪。
func Init(ctx context.Context, cfg Config, service string, logger *slog.Logger) *sdktrace.TracerProvider {
	if !cfg.Enabled {
		otel.SetTracerProvider(noop.NewTracerProvider())
		return nil
	}
	// 忽略外部错误原文，避免泄露地址、元数据或响应内容。
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) { logger.Warn("OpenTelemetry 追踪处理失败") }))
	exporter, err := NewExporter(ctx, cfg.Endpoint)
	if err != nil {
		logger.Warn("无法初始化链路导出，当前进程关闭追踪")
		otel.SetTracerProvider(noop.NewTracerProvider())
		return nil
	}
	tp := newProvider(service, cfg.SampleRatio, exporter)
	otel.SetTracerProvider(tp)
	return tp
}

// NewExporter 连接内网 OTLP gRPC 接收端，由 Provider 关闭。直接交给拨号器解析主机，
// 避免容器 DNS 不支持 gRPC 服务配置 TXT 查询时阻塞整批导出。
func NewExporter(ctx context.Context, endpoint string) (sdktrace.SpanExporter, error) {
	return otlptracegrpc.New(ctx, otlptracegrpc.WithEndpoint("passthrough:///"+endpoint), otlptracegrpc.WithInsecure(),
		otlptracegrpc.WithTimeout(2*time.Second), otlptracegrpc.WithRetry(otlptracegrpc.RetryConfig{Enabled: false}))
}

// newProvider 仅对新根按 Trace ID 采样，异步续接遵循父级决定。
func newProvider(service string, ratio float64, exporter sdktrace.SpanExporter) *sdktrace.TracerProvider {
	return sdktrace.NewTracerProvider(
		sdktrace.WithResource(resource.NewSchemaless(attribute.String("service.name", service))),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio))),
		sdktrace.WithBatcher(exporter, sdktrace.WithMaxQueueSize(2048), sdktrace.WithMaxExportBatchSize(256),
			sdktrace.WithBatchTimeout(time.Second), sdktrace.WithExportTimeout(2*time.Second)),
	)
}

// Shutdown 在业务排空后给最后一批 Span 独立的刷新预算。超时不阻止进程退出。
func Shutdown(ctx context.Context, tp *sdktrace.TracerProvider, logger *slog.Logger) {
	if tp == nil {
		return
	}
	drain, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := tp.Shutdown(drain); err != nil {
		logger.Warn("链路导出未能在停机前完成")
	}
}

// Start 使用当前进程的 Provider 创建业务 Span，调用方负责结束。
func Start(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	return otel.Tracer("github.com/nico-hua/hooklane").Start(ctx, name, opts...)
}

// Fail 只记录调用方定义的固定错误分类，禁止传入错误原文。
func Fail(span trace.Span, category string) {
	span.SetStatus(codes.Error, category)
	span.SetAttributes(attribute.String("error.type", category))
}
