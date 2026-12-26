package metrics

// SampleBacklog 同时更新同一时刻的到期任务总量和最老任务等待秒数。
func (m *Worker) SampleBacklog(ready int64, oldestSeconds float64) {
	m.ready.Set(float64(ready))
	m.age.Set(oldestSeconds)
}

// SamplePending 更新最近一次成功查询到的队列等待数量。
func (m *Worker) SamplePending(n int) {
	m.pending.Set(float64(n))
}

// SetPaused 由 Relay 在水位状态变更时调用，重复采样不会增加触发次数。
func (m *Worker) SetPaused(paused bool) {
	if m == nil {
		return
	}
	if paused {
		m.paused.Set(1)
		m.pressure.Inc()
	} else {
		m.paused.Set(0)
	}
}

// Publish 在发布结果已成功回写且租约仍有效时统计，忽略失效的重复发布。
func (m *Worker) Publish(success bool) {
	if m == nil {
		return
	}
	result := "failure"
	if success {
		result = "success"
	}
	m.published.WithLabelValues(result).Inc()
}
