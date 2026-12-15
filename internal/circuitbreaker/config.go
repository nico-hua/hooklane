package circuitbreaker

import (
	"errors"
	"time"
)

// Config 是同一集群各消费者共用的端点熔断策略，探测租期由任务超时推导。
type Config struct {
	Window           time.Duration
	MinRequests      int
	FailureThreshold int
	OpenDuration     time.Duration
	ProbeLease       time.Duration
}

// Validate 限制秒桶数量和毫秒租期，避免 Redis 脚本处理无界窗口。
func (c Config) Validate() error {
	switch {
	case c.Window < time.Second || c.Window > time.Hour || c.Window%time.Second != 0:
		return errors.New("CIRCUIT_BREAKER_WINDOW 必须为 1 到 3600 整秒")
	case c.MinRequests < 1 || c.MinRequests > 1000000:
		return errors.New("CIRCUIT_BREAKER_MIN_REQUESTS 必须为 1 到 1000000")
	case c.FailureThreshold < 1 || c.FailureThreshold > 100:
		return errors.New("CIRCUIT_BREAKER_FAILURE_THRESHOLD 必须为 1 到 100 的整数百分比")
	case c.OpenDuration < time.Millisecond || c.OpenDuration > 24*time.Hour || c.OpenDuration%time.Millisecond != 0:
		return errors.New("CIRCUIT_BREAKER_OPEN_DURATION 必须为 1ms 到 24h 的整毫秒")
	case c.ProbeLease < time.Millisecond || c.ProbeLease > 24*time.Hour:
		return errors.New("探测租期必须在 1ms 到 24h 之间")
	}
	return nil
}
