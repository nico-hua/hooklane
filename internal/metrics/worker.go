package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Worker 汇集单个 Worker 的发布、消费、恢复和清理指标，所有组件共享同一实例。
type Worker struct {
	registry                                              *prometheus.Registry
	active, ready, age, pending, paused                   prometheus.Gauge
	pressure, retries, deadLetters, circuitOpen           prometheus.Counter
	cleanupDeleted, cleanupErrors                         prometheus.Counter
	published, attempts, deliveries, deferred, recoveries *prometheus.CounterVec
	duration, firstDelay, cleanupDuration                 prometheus.Histogram
}

// NewWorker 创建独立注册表。每个标签仅使用业务代码预定义的有限分类。
func NewWorker() *Worker {
	r := newRegistry()
	f := promauto.With(r)
	return &Worker{
		registry:    r,
		active:      f.NewGauge(prometheus.GaugeOpts{Name: "hooklane_worker_active", Help: "当前进程正在处理的投递任务数。"}),
		ready:       f.NewGauge(prometheus.GaugeOpts{Name: "hooklane_outbox_ready", Help: "当前到期可领取的发布任务数，含过期租约。"}),
		age:         f.NewGauge(prometheus.GaugeOpts{Name: "hooklane_outbox_oldest_due_age_seconds", Help: "最早到期的可领取任务已等待的秒数。"}),
		pending:     f.NewGauge(prometheus.GaugeOpts{Name: "hooklane_queue_pending", Help: "Asynq delivery 队列待消费任务数。"}),
		paused:      f.NewGauge(prometheus.GaugeOpts{Name: "hooklane_relay_paused", Help: "本进程的 Relay 是否因达到高水位而暂停。"}),
		pressure:    f.NewCounter(prometheus.CounterOpts{Name: "hooklane_backpressure_total", Help: "本 Relay 进入高水位暂停状态的次数。"}),
		retries:     f.NewCounter(prometheus.CounterOpts{Name: "hooklane_retries_total", Help: "已提交的 HTTP 业务重试排期次数。"}),
		deadLetters: f.NewCounter(prometheus.CounterOpts{Name: "hooklane_dead_letters_total", Help: "投递进入死信状态的次数。"}),
		circuitOpen: f.NewCounter(prometheus.CounterOpts{Name: "hooklane_circuit_open_total", Help: "端点熔断器进入 Open 的次数。"}),
		published:   counterBy(r, "outbox_publish_total", "已确认的发布结果次数。", "result", "success", "failure"),
		attempts:    counterBy(r, "delivery_attempts_total", "投递尝试已持久化的执行结果次数。", "result", "succeeded", "failed", "unknown"),
		deliveries:  counterBy(r, "deliveries_total", "投递进入终态的次数。", "result", "succeeded", "dead_letter"),
		deferred: counterBy(r, "delivery_deferred_total", "投递在创建尝试前成功延期的次数。", "reason",
			"organisation_concurrency", "endpoint_concurrency", "concurrency_unavailable", "rate_limited",
			"limiter_unavailable", "circuit_open", "probe_busy", "breaker_unavailable"),
		recoveries: counterBy(r, "recoveries_total", "故障恢复事务成功处理的投递数量。", "type", "pending", "processing"),
		duration: f.NewHistogram(prometheus.HistogramOpts{Name: "hooklane_delivery_duration_seconds", Help: "已落库的实际 HTTP 投递耗时（秒）。",
			Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 15, 30, 60, 120}}),
		firstDelay: f.NewHistogram(prometheus.HistogramOpts{Name: "hooklane_delivery_first_attempt_delay_seconds", Help: "事件创建至首次尝试开始的等待时间（秒）。",
			Buckets: []float64{.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600, 1800, 3600, 21600, 86400}}),
		cleanupDeleted: f.NewCounter(prometheus.CounterOpts{
			Name: "hooklane_outbox_cleanup_deleted_total",
			Help: "各批清理事务提交后实际删除的历史 Outbox 行数，不含试运行。",
		}),
		cleanupErrors: f.NewCounter(prometheus.CounterOpts{
			Name: "hooklane_outbox_cleanup_errors_total",
			Help: "发生错误的 Outbox 清理轮次。",
		}),
		cleanupDuration: f.NewHistogram(prometheus.HistogramOpts{
			Name:    "hooklane_outbox_cleanup_duration_seconds",
			Help:    "每轮 Outbox 清理耗时（秒），包含试运行和失败轮次。",
			Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120, 300},
		}),
	}
}

// Handler 返回当前 Worker 的抓取处理器。
func (m *Worker) Handler() http.Handler { return handler(m.registry) }

// Gatherer 提供注册表的只读视图，供进程内核验使用。
func (m *Worker) Gatherer() prometheus.Gatherer { return m.registry }

// StartTask 在消费者开始处理任务时增加在途计数。
func (m *Worker) StartTask() {
	if m != nil {
		m.active.Inc()
	}
}

// EndTask 在处理函数退出时归还计数，包括中途取消和异常退出。
func (m *Worker) EndTask() {
	if m != nil {
		m.active.Dec()
	}
}

// Recover 在事务提交后按丢失任务或过期租约累计恢复记录。
func (m *Worker) Recover(kind string) {
	if m != nil {
		m.recoveries.WithLabelValues(kind).Inc()
	}
}

// CircuitOpened 仅在 Redis 原子操作确认发生状态转换时计数。
func (m *Worker) CircuitOpened() {
	if m != nil {
		m.circuitOpen.Inc()
	}
}
