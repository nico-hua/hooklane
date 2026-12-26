// Package concurrency 在多个消费者之间共享组织和端点的投递并发额度。
package concurrency

import (
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

//go:embed acquire.lua
var acquireSource string

//go:embed release.lua
var releaseSource string

var (
	acquireScript = redis.NewScript(acquireSource)
	releaseScript = redis.NewScript(releaseSource)

	// ErrOrganisationFull 表示该组织所有项目已用完共享额度。
	ErrOrganisationFull = errors.New("组织并发已满")
	// ErrEndpointFull 表示该端点暂时不能接收更多并行投递。
	ErrEndpointFull = errors.New("端点并发已满")
	errUnavailable  = errors.New("并发许可暂不可用")
)

// Limiter 借用 Worker 的 Redis 连接池，端点上限由每次领取的执行租约提供。
type Limiter struct {
	client          *redis.Client
	organisationMax int
	lease           time.Duration
}

// New 创建并发控制器，租期应覆盖本次任务的最大执行时间和清理余量。
func New(client *redis.Client, organisationMax int, lease time.Duration) *Limiter {
	return &Limiter{client: client, organisationMax: organisationMax, lease: lease}
}

// Permit 仅持有本次申请的随机标识，任务换代或重复执行时不能复用。
type Permit struct {
	client *redis.Client
	keys   []string
	id     string
}

// Acquire 一次脚本同时申请两级额度。请求超时可能已写入 Redis，此时禁止发送，由租约回收。
func (l *Limiter) Acquire(ctx context.Context, organisationID, endpointID string, endpointMax int32) (Permit, error) {
	if l == nil || l.client == nil || l.organisationMax < 1 || l.lease < time.Millisecond ||
		organisationID == "" || endpointID == "" || endpointMax < 1 {
		return Permit{}, errUnavailable
	}
	// 两个键共用组织哈希标签，使同一组织下所有项目共享额度并落在同一 Redis 槽。
	prefix := "hooklane:concurrency:{" + organisationID + "}:"
	keys := []string{prefix + "organisation", prefix + "endpoint:" + endpointID}
	id := rand.Text()
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	result, err := acquireScript.Run(ctx, l.client, keys, id, l.lease.Milliseconds(), l.organisationMax, endpointMax).Text()
	if err != nil {
		return Permit{}, errUnavailable
	}
	switch result {
	case "granted":
		return Permit{client: l.client, keys: keys, id: id}, nil
	case "organisation":
		return Permit{}, ErrOrganisationFull
	case "endpoint":
		return Permit{}, ErrEndpointFull
	default:
		return Permit{}, errUnavailable
	}
}

// Release 只删除本次许可，重复释放和释放已过期的许可都安全。调用方可在原任务取消后独立限时清理。
func (p Permit) Release(ctx context.Context) error {
	if p.id == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return releaseScript.Run(ctx, p.client, p.keys, p.id).Err()
}
