// Package circuitbreaker 以端点为粒度协调多个 Worker 的熔断统计和半开探测。
package circuitbreaker

import (
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/redis/go-redis/v9"
)

//go:embed allow.lua
var allowSource string

//go:embed record.lua
var recordSource string

//go:embed release.lua
var releaseSource string

//go:embed status.lua
var statusSource string

var (
	allowScript    = redis.NewScript(allowSource)
	recordScript   = redis.NewScript(recordSource)
	releaseScript  = redis.NewScript(releaseSource)
	statusScript   = redis.NewScript(statusSource)
	errUnavailable = errors.New("熔断状态暂不可用")
)

// 空闲状态保留两天，覆盖最长冷却和探测租期，统计窗口单独过期。
const stateTTL = 48 * 60 * 60

// Reader 仅提供只读状态查询，借用调用方持有的连接池。
type Reader struct {
	client *redis.Client
}

// NewReader 为 API 创建只读查询对象，不在启动时探测 Redis。
func NewReader(client *redis.Client) Reader {
	return Reader{client: client}
}

// Breaker 与同进程的限流器共用 Redis，策略在 Worker 启动时校验。
type Breaker struct {
	Reader
	cfg     Config
	metrics *metrics.Worker
}

// WithMetrics 返回绑定进程指标的熔断器副本，底层仍然共享 Redis 连接池。
func (b Breaker) WithMetrics(m *metrics.Worker) *Breaker {
	b.metrics = m
	return &b
}

// New 创建熔断器，连接池由进程关闭。
func New(client *redis.Client, cfg Config) *Breaker {
	return &Breaker{Reader: NewReader(client), cfg: cfg}
}

// Permit 仅对申请时的端点和状态版本有效，探测还必须持有未过期的令牌。
type Permit struct {
	endpointID, version, token string
	Wait                       time.Duration
	ProbeBusy                  bool
}

// Allowed 表示当前请求是否持有执行资格。
func (p Permit) Allowed() bool { return p.version != "" }

// Probe 标识需要上报结果或主动释放的半开资格。
func (p Permit) Probe() bool { return p.token != "" }

// keys 让同一端点的两个键始终落在同一 Redis 哈希槽。
func keys(id string) []string {
	prefix := "hooklane:breaker:{" + id + "}:"
	return []string{prefix + "state", prefix + "window"}
}

// Allow 用随机版本避免旧结果在状态键过期重建后生效。拒绝时返回 Redis 计算的等待时间。
func (b *Breaker) Allow(ctx context.Context, endpointID string) (Permit, error) {
	if b == nil || b.client == nil || endpointID == "" {
		return Permit{}, errUnavailable
	}
	if err := b.cfg.Validate(); err != nil {
		return Permit{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	token := rand.Text()
	row, err := allowScript.Run(ctx, b.client, keys(endpointID), rand.Text(), token, b.cfg.ProbeLease.Milliseconds(), stateTTL).StringSlice()
	if err != nil || len(row) != 3 {
		return Permit{}, errUnavailable
	}
	wait, err := strconv.ParseInt(row[2], 10, 64)
	if err != nil || wait < 0 || wait > stateTTL*1000 {
		return Permit{}, errUnavailable
	}
	if wait > 0 {
		return Permit{Wait: time.Duration(wait) * time.Millisecond, ProbeBusy: row[0] == "half_open"}, nil
	}
	if row[1] == "" || (row[0] != "closed" && row[0] != "half_open") {
		return Permit{}, errUnavailable
	}
	permit := Permit{endpointID: endpointID, version: row[1]}
	if row[0] == "half_open" {
		permit.token = token
	}
	return permit, nil
}

// Record 仅接收明确计入分母的成功或失败。脚本忽略过期结果，网络错误不得触发重复发送。
func (b *Breaker) Record(ctx context.Context, p Permit, success bool) error {
	if !p.Allowed() {
		return errors.New("缺少熔断执行资格")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	opened, err := recordScript.Run(ctx, b.client, keys(p.endpointID), p.version, p.token, success,
		int(b.cfg.Window/time.Second), b.cfg.MinRequests, b.cfg.FailureThreshold, b.cfg.OpenDuration.Milliseconds(),
		rand.Text(), stateTTL).Int()
	if err == nil && opened == 1 {
		b.metrics.CircuitOpened()
	}
	return err
}

// Release 归还未产生有效样本的探测资格，旧令牌无法释放后继 Worker 的探测。
func (b *Breaker) Release(ctx context.Context, p Permit) error {
	if !p.Probe() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return releaseScript.Run(ctx, b.client, keys(p.endpointID)[:1], p.version, p.token).Err()
}

// Snapshot 是可公开的实时窗口统计，不包含版本和探测令牌。
type Snapshot struct {
	State         string     `json:"state"`
	TotalRequests int64      `json:"total_requests"`
	SuccessCount  int64      `json:"success_count"`
	FailureCount  int64      `json:"failure_count"`
	FailureRate   float64    `json:"failure_rate"`
	OpenUntil     *time.Time `json:"open_until"`
}

// Status 通过只读脚本获取一致快照，按窗口内的有效请求计算两位小数的失败百分比。
func (r Reader) Status(ctx context.Context, endpointID string) (Snapshot, error) {
	if r.client == nil || endpointID == "" {
		return Snapshot{}, errUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	row, err := statusScript.RunRO(ctx, r.client, keys(endpointID)).StringSlice()
	if err != nil || len(row) != 4 {
		return Snapshot{}, errUnavailable
	}
	if row[0] != "closed" && row[0] != "open" && row[0] != "half_open" {
		return Snapshot{}, errUnavailable
	}
	s := Snapshot{State: row[0]}
	var until int64
	for i, field := range []*int64{&s.SuccessCount, &s.FailureCount, &until} {
		*field, err = strconv.ParseInt(row[i+1], 10, 64)
		if err != nil || *field < 0 {
			return Snapshot{}, errUnavailable
		}
	}
	if until > 0 {
		t := time.UnixMilli(until).UTC()
		s.OpenUntil = &t
	}
	s.TotalRequests = s.SuccessCount + s.FailureCount
	if s.TotalRequests > 0 {
		s.FailureRate = math.Round(float64(s.FailureCount)*10000/float64(s.TotalRequests)) / 100
	}
	return s, nil
}
