// Package retry 定期推进到期的业务重试，发布和消费由其他组件负责。
package retry

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nico-hua/hooklane/internal/event_deliveries"
)

// Config 控制串行扫描的周期和每个调度事务的规模。
type Config struct {
	Interval  time.Duration
	BatchSize int
}

// Validate 限制扫描频率和事务内持有的投递锁数量。
func (c Config) Validate() error {
	switch {
	case c.Interval < time.Millisecond || c.Interval > time.Hour:
		return errors.New("DELIVERY_RETRY_INTERVAL 必须在 1ms 到 1h 之间")
	case c.BatchSize < 1 || c.BatchSize > 500:
		return errors.New("DELIVERY_RETRY_BATCH_SIZE 必须在 1 到 500 之间")
	}
	return nil
}

// Scheduler 借用消费者的投递服务，不持有队列连接或独立的数据库连接池。
type Scheduler struct {
	deliveries *eventdeliveries.Service
	cfg        Config
	logger     *slog.Logger
}

// New 校验调度配置和依赖，调用方负责启动循环并等待其退出。
func New(deliveries *eventdeliveries.Service, cfg Config, logger *slog.Logger) (*Scheduler, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if deliveries == nil || logger == nil {
		return nil, errors.New("重试调度缺少投递服务或日志记录器")
	}
	return &Scheduler{deliveries: deliveries, cfg: cfg, logger: logger}, nil
}

// RunOnce 限时处理一批到期投递，返回事务实际提交的数量。
func (s *Scheduler) RunOnce(ctx context.Context) (int, error) {
	dbCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return s.deliveries.ScheduleRetries(dbCtx, s.cfg.BatchSize)
}

// Run 启动时立即扫描，之后每批结束再计时。临时故障不退出，停机时取消扫描和等待。
func (s *Scheduler) Run(ctx context.Context) {
	for ctx.Err() == nil {
		_, err := s.RunOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.logger.ErrorContext(ctx, "重试调度扫描失败", "timeout", errors.Is(err, context.DeadlineExceeded))
		}
		timer := time.NewTimer(s.cfg.Interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
