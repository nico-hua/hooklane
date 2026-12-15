package queue

import (
	"time"

	"github.com/redis/go-redis/v9"
)

// Config 指定 Worker 和 API 状态查询使用的 Redis 实例和逻辑数据库。
type Config struct {
	Addr     string
	Password string
	DB       int
}

// NewClient 为端点保护和只读状态查询创建延迟连接的 Redis 客户端，调用方负责关闭。
// 脚本结果不确定时不自动重试，避免重复扣减令牌或重复统计请求。
func (c Config) NewClient() *redis.Client {
	return redis.NewClient(&redis.Options{
		Addr: c.Addr, Password: c.Password, DB: c.DB,
		MaxRetries: -1, ContextTimeoutEnabled: true, PoolTimeout: time.Second,
		DialTimeout: time.Second, ReadTimeout: time.Second, WriteTimeout: time.Second,
	})
}
