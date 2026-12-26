package tracing

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Middleware 按路由模板创建入口 Span，跳过监控流量，不读取认证头、完整路径或正文。
func Middleware(c *gin.Context) {
	route := c.FullPath()
	switch route {
	case "/metrics", "/livez", "/readyz":
		c.Next()
		return
	case "":
		route = "unmatched"
	}
	method := c.Request.Method
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete, http.MethodHead, http.MethodOptions, http.MethodConnect, http.MethodTrace:
	default:
		method = "_OTHER"
	}
	headers := c.Request.Header
	parent := ""
	if values := headers.Values("Traceparent"); len(values) == 1 {
		parent = values[0]
	}
	// W3C 允许多个 tracestate 请求头，按接收顺序合并后统一校验。
	ctx := Restore(c.Request.Context(), parent, strings.Join(headers.Values("Tracestate"), ","))
	ctx, span := Start(ctx, method+" "+route, trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attribute.String("http.request.method", method), attribute.String("http.route", route)))
	defer span.End()
	c.Request = c.Request.WithContext(ctx)
	c.Next()
	status := c.Writer.Status()
	span.SetAttributes(attribute.Int("http.response.status_code", status))
	if status >= 500 {
		Fail(span, "server_error")
	}
}
