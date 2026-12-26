package metrics

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
)

// API 持有同一进程内 HTTP 请求和事件接入共用的指标。
type API struct {
	registry   *prometheus.Registry
	requests   *prometheus.CounterVec
	duration   *prometheus.HistogramVec
	events     prometheus.Counter
	duplicates prometheus.Counter
}

// NewAPI 为每个服务实例创建独立注册表，重复装配路由不会共享计数。
func NewAPI() *API {
	m := &API{
		registry: newRegistry(),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "hooklane_http_requests_total",
			Help: "按方法、路由模板和响应状态码统计的请求总数。",
		}, []string{"method", "route", "status"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "hooklane_http_request_duration_seconds",
			Help:    "从进入路由中间件到完成请求处理的耗时（秒）。",
			Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
		}, []string{"method", "route"}),
		events: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "hooklane_events_total",
			Help: "成功提交的新增事件数，包含未匹配到订阅的事件。",
		}),
		duplicates: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "hooklane_event_duplicates_total",
			Help: "幂等键和内容均匹配并成功复用历史结果的请求数。",
		}),
	}
	m.registry.MustRegister(m.requests, m.duration, m.events, m.duplicates)
	return m
}

// Handler 只导出当前服务注册的指标。
func (m *API) Handler() http.Handler {
	return handler(m.registry)
}

// Middleware 在鉴权及业务处理完成后记录最终响应，抓取自身的请求不计入业务流量。
func (m *API) Middleware(c *gin.Context) {
	route := c.FullPath()
	if route == "/metrics" {
		c.Next()
		return
	}
	// 未匹配的路径和任意自定义方法来自客户端，统一归类以限制标签基数。
	if route == "" {
		route = "unmatched"
	}
	method := c.Request.Method
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete,
		http.MethodHead, http.MethodOptions, http.MethodConnect, http.MethodTrace:
	default:
		method = "OTHER"
	}
	start := time.Now()
	c.Next()
	m.duration.WithLabelValues(method, route).Observe(time.Since(start).Seconds())
	m.requests.WithLabelValues(method, route, strconv.Itoa(c.Writer.Status())).Inc()
}

// RecordEvent 只在接入事务成功提交后区分新建和幂等重放，冲突及回滚不计数。
func (m *API) RecordEvent(created bool) {
	if created {
		m.events.Inc()
	} else {
		m.duplicates.Inc()
	}
}
