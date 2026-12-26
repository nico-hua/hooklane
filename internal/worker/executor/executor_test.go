package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nico-hua/hooklane/internal/dispatcher"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestOutcome 区分明确失败和已发送但无法确定结果的请求，保留错误分类与执行耗时。
func TestOutcome(t *testing.T) {
	for _, tc := range []struct {
		code      int
		kind      string
		uncertain bool
		want      string
	}{
		{200, "", false, "succeeded"},
		{299, "", false, "succeeded"},
		{302, "http_status", false, "failed"},
		{429, "http_status", false, "failed"},
		{500, "http_status", false, "failed"},
		{0, "connection_failed", false, "failed"},
		{0, "blocked_target", false, "failed"},
		{0, "timeout", false, "failed"},
		{0, "timeout", true, "unknown"},
		{0, "connection_lost", true, "unknown"},
	} {
		result := outcome(dispatcher.Result{StatusCode: tc.code, ErrorKind: tc.kind, Uncertain: tc.uncertain, Duration: time.Second})
		if result.Status != tc.want || result.HTTPStatusCode != tc.code || result.ErrorMessage != tc.kind || result.Duration != time.Second {
			t.Errorf("状态码 %d、类别 %q、结果不确定 %t 的映射错误", tc.code, tc.kind, tc.uncertain)
		}
	}
	invalid := outcome(dispatcher.Result{StatusCode: 600, ErrorKind: "http_status"})
	if invalid.Status != "failed" || invalid.HTTPStatusCode != 0 || invalid.ErrorMessage != "invalid_response" {
		t.Fatal("非标准状态码不得破坏数据库约束并触发反复恢复")
	}
}

// TestInsufficientBudget 验证任务剩余时间不足以回写时，不进入准备事务或发出请求。
func TestInsufficientBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), WriteReserve/2)
	defer cancel()
	if err := new(Executor).Execute(ctx, eventdeliveries.Lease{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("未为结果回写预留时间，错误 %v", err)
	}
}

type sensitiveSender struct{}

// Send 模拟异常的外部服务，故意将敏感数据放在错误和响应中。
func (sensitiveSender) Send(context.Context, dispatcher.Request) dispatcher.Result {
	return dispatcher.Result{StatusCode: 503, ErrorKind: "private-error", Body: "private-response"}
}

// TestDispatchTracePrivacy 只允许已知的分类进入追踪，不采集地址、正文、密钥或底层错误原文。
func TestDispatchTracePrivacy(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	defer otel.SetTracerProvider(previous)
	executor := Executor{sender: sensitiveSender{}}
	result := executor.dispatch(t.Context(), dispatcher.Request{
		TargetURL: "https://private-target.example", Data: []byte("private-body"), SigningSecret: []byte("private-secret"),
	})
	if err := provider.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if result.HTTPStatusCode != 503 || result.Status != "failed" {
		t.Fatal("追踪不应改变业务结果")
	}
	spans := recorder.Ended()
	if len(spans) != 1 || spans[0].Name() != "http.dispatch" || spans[0].Status().Code != codes.Error {
		t.Fatal("投递错误未被记录")
	}
	span := spans[0]
	if strings.Contains(fmt.Sprint(span.Attributes(), span.Status(), span.Events()), "private-") {
		t.Fatal("投递追踪包含敏感信息")
	}
	for _, attr := range span.Attributes() {
		if attr.Key == "http.response.status_code" && attr.Value.AsInt64() == 503 {
			return
		}
	}
	t.Fatal("投递追踪缺少实际 HTTP 状态码")
}
