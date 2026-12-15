// Package ratelimit 使用 Redis 共享每个端点的投递令牌。
package ratelimit

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

// Limiter 借用进程管理的 Redis 连接池，多个执行协程可以共享同一实例。
type Limiter struct {
	client *redis.Client
}

// New 创建限流器，不预先建立网络连接。
func New(client *redis.Client) *Limiter {
	return &Limiter{client: client}
}

// Allow 尝试领取一个令牌，未获准时返回预计等待时间。Redis 错误不能视为允许。
func (l *Limiter) Allow(ctx context.Context, endpointID string, rate, burst int32) (bool, time.Duration, error) {
	if rate == 0 && burst == 0 {
		return true, 0, nil
	}
	if endpointID == "" || rate < 1 || burst < 1 || rate > 10000 || burst > 10000 {
		return false, 0, errors.New("端点限流参数无效")
	}
	if l == nil || l.client == nil {
		return false, 0, errors.New("未配置限流连接")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	key := "hooklane:ratelimit:endpoint:{" + endpointID + "}"
	wait, err := tokenBucket.Run(ctx, l.client, []string{key}, rate, burst).Int64()
	if err != nil {
		return false, 0, err
	}
	if wait < 0 || wait > 1000000 {
		return false, 0, errors.New("限流脚本返回了无效的等待时间")
	}
	return wait == 0, time.Duration(wait) * time.Microsecond, nil
}
