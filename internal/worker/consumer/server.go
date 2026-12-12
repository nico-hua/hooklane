package consumer

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/hibiken/asynq"
	"github.com/nico-hua/hooklane/internal/queue"
)

// Server 由 Worker 持有。Asynq 管理消费并发和独立的 Redis 连接池。
type Server struct {
	server *asynq.Server
	mux    *asynq.ServeMux
	gate   sync.RWMutex
	closed bool
}

// NewServer 只订阅投递队列，不启动消费。执行器和业务超时由传入的 Handler 管理。
func NewServer(cfg queue.Config, concurrency int, timeout time.Duration, handler asynq.Handler) (*Server, error) {
	if handler == nil || concurrency < 1 || timeout <= 0 {
		return nil, errors.New("缺少投递处理器或消费者参数无效")
	}
	mux := asynq.NewServeMux()
	mux.Handle(queue.TaskType, handler)
	server := asynq.NewServer(asynq.RedisClientOpt{
		Addr: cfg.Addr, Password: cfg.Password, DB: cfg.DB,
		DialTimeout: time.Second, ReadTimeout: time.Second, WriteTimeout: time.Second,
	}, asynq.Config{
		Queues:                   map[string]int{queue.QueueName: 1},
		Concurrency:              concurrency,
		ShutdownTimeout:          timeout + time.Second,
		DelayedTaskCheckInterval: time.Second,
		RetryDelayFunc:           retryDelay,
		LogLevel:                 asynq.ErrorLevel,
	})
	return &Server{server: server, mux: mux}, nil
}

// retryDelay 对领取前故障逐次退避。旧队列任务的重试计数也可能超过当前上限。
func retryDelay(n int, _ error, _ *asynq.Task) time.Duration {
	return time.Second << min(n, queue.MaxRetries)
}

// Start 异步启动调度，由调用方负责停止领取和关闭服务。
func (s *Server) Start() error {
	return s.server.Start(asynq.HandlerFunc(s.dispatch))
}

// dispatch 拒绝未知类型，并为已入队的旧任务补上重试上限。Asynq 超时退出时业务协程可能仍在清理资源。
func (s *Server) dispatch(ctx context.Context, task *asynq.Task) error {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if s.closed {
		return context.Canceled
	}
	if task.Type() != queue.TaskType {
		return fmt.Errorf("未知投递任务类型: %w", asynq.SkipRetry)
	}
	err := s.mux.ProcessTask(ctx, task)
	if retries, ok := asynq.GetRetryCount(ctx); err != nil && ok && retries >= queue.MaxRetries {
		return fmt.Errorf("%w: %w", err, asynq.SkipRetry)
	}
	return err
}

// Stop 停止从 Redis 领取新任务，在途任务仍可使用数据库。
func (s *Server) Stop() {
	s.server.Stop()
}

// Shutdown 等待 Asynq 排空或取消在途任务，并等待遵守 Context 的处理器退出后再允许关闭数据库。
func (s *Server) Shutdown() {
	s.server.Shutdown()
	s.gate.Lock()
	s.closed = true
	s.gate.Unlock()
}
