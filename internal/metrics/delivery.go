package metrics

import "time"

// ObserveFirstAttempt 仅在首条尝试提交后记录等待，调度代次可能已经多次变化。
func (m *Worker) ObserveFirstAttempt(delay time.Duration) {
	if m != nil {
		m.firstDelay.Observe(max(0, delay.Seconds()))
	}
}

// ObserveDeliveryHTTP 按秒记录实际 HTTP 调用时长。
func (m *Worker) ObserveDeliveryHTTP(duration time.Duration) {
	if m != nil {
		m.duration.Observe(duration.Seconds())
	}
}

// FinishAttempt 记录一次尝试的最终结果，包括执行中断后恢复为未知的记录。
func (m *Worker) FinishAttempt(result string) {
	if m != nil {
		m.attempts.WithLabelValues(result).Inc()
	}
}

// FinishDelivery 统计投递终态，手动重放后允许同一投递再次到达终态。
func (m *Worker) FinishDelivery(result string) {
	if m == nil {
		return
	}
	m.deliveries.WithLabelValues(result).Inc()
	if result == "dead_letter" {
		m.deadLetters.Inc()
	}
}

// ScheduleRetry 仅在安排新的 HTTP 业务重试时累计一次。
func (m *Worker) ScheduleRetry() {
	if m != nil {
		m.retries.Inc()
	}
}

// DeferDelivery 记录已经通过业务校验并完成调度换代的延期原因。
func (m *Worker) DeferDelivery(reason string) {
	if m != nil {
		m.deferred.WithLabelValues(reason).Inc()
	}
}
