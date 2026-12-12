package main

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nico-hua/hooklane/database/postgres"
	"github.com/nico-hua/hooklane/internal/common/envconfig"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/worker/consumer"
	"github.com/nico-hua/hooklane/internal/worker/producer"
)

type config struct {
	db              postgres.Config
	redis           queue.Config
	relay           producer.Config
	relayEnabled    bool
	consumerEnabled bool
	concurrency     int
	leaseDuration   time.Duration
	taskTimeout     time.Duration
}

// loadConfig 读取 Worker 的数据库、队列和调度参数，启动时不依赖 Redis 在线或 API 签名密钥。
func loadConfig() (config, error) {
	db, err := envconfig.Postgres()
	if err != nil {
		return config{}, err
	}
	addr := envconfig.Or("REDIS_ADDR", "localhost:6379")
	if !validRedisAddr(addr) {
		return config{}, errors.New("REDIS_ADDR 必须包含主机名或 IP 地址及有效端口")
	}
	index, err := strconv.ParseUint(envconfig.Or("REDIS_DB", "0"), 10, 31)
	if err != nil {
		return config{}, errors.New("REDIS_DB 必须是非负整数")
	}
	var relay producer.Config
	relay.PollInterval, err = time.ParseDuration(envconfig.Or("OUTBOX_POLL_INTERVAL", "1s"))
	if err != nil {
		return config{}, errors.New("OUTBOX_POLL_INTERVAL 必须是有效时长")
	}
	relay.BatchSize, err = strconv.Atoi(envconfig.Or("OUTBOX_BATCH_SIZE", "50"))
	if err != nil {
		return config{}, errors.New("OUTBOX_BATCH_SIZE 必须是整数")
	}
	relay.LeaseDuration, err = time.ParseDuration(envconfig.Or("OUTBOX_LEASE_DURATION", "30s"))
	if err != nil {
		return config{}, errors.New("OUTBOX_LEASE_DURATION 必须是有效时长")
	}
	relay.PublishConcurrency, err = strconv.Atoi(envconfig.Or("OUTBOX_PUBLISH_CONCURRENCY", "5"))
	if err != nil {
		return config{}, errors.New("OUTBOX_PUBLISH_CONCURRENCY 必须是整数")
	}
	relay.PublishTimeout, err = time.ParseDuration(envconfig.Or("OUTBOX_PUBLISH_TIMEOUT", "3s"))
	if err != nil {
		return config{}, errors.New("OUTBOX_PUBLISH_TIMEOUT 必须是有效时长")
	}
	if err := relay.Validate(); err != nil {
		return config{}, err
	}
	relayEnabled, err := strconv.ParseBool(envconfig.Or("OUTBOX_RELAY_ENABLED", "true"))
	if err != nil {
		return config{}, errors.New("OUTBOX_RELAY_ENABLED 必须是布尔值")
	}
	consumerEnabled, err := strconv.ParseBool(envconfig.Or("DELIVERY_CONSUMER_ENABLED", "false"))
	if err != nil {
		return config{}, errors.New("DELIVERY_CONSUMER_ENABLED 必须是布尔值")
	}
	concurrency, err := strconv.Atoi(envconfig.Or("WORKER_CONCURRENCY", "10"))
	if err != nil {
		return config{}, errors.New("WORKER_CONCURRENCY 必须是整数")
	}
	lease, err := time.ParseDuration(envconfig.Or("DELIVERY_LEASE_DURATION", "30s"))
	if err != nil {
		return config{}, errors.New("DELIVERY_LEASE_DURATION 必须是有效时长")
	}
	timeout, err := time.ParseDuration(envconfig.Or("DELIVERY_TASK_TIMEOUT", "15s"))
	if err != nil {
		return config{}, errors.New("DELIVERY_TASK_TIMEOUT 必须是有效时长")
	}
	if err := consumer.ValidateConfig(concurrency, lease, timeout); err != nil {
		return config{}, err
	}
	return config{
		db:              db,
		redis:           queue.Config{Addr: addr, Password: os.Getenv("REDIS_PASSWORD"), DB: int(index)},
		relay:           relay,
		relayEnabled:    relayEnabled,
		consumerEnabled: consumerEnabled,
		concurrency:     concurrency,
		leaseDuration:   lease,
		taskTimeout:     timeout,
	}, nil
}

// validRedisAddr 只校验地址格式，不解析 DNS，以便 Redis 暂时不可用时 Worker 仍可启动。
func validRedisAddr(addr string) bool {
	host, rawPort, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	port, err := strconv.ParseUint(rawPort, 10, 16)
	if err != nil || port == 0 {
		return false
	}
	if strings.HasPrefix(addr, "[") {
		ip, err := netip.ParseAddr(host)
		return err == nil && ip.Is6()
	}
	host = strings.TrimSuffix(host, ".")
	if strings.Count(host, ".") == 3 && strings.Trim(host, "0123456789.") == "" {
		ip, err := netip.ParseAddr(host)
		return err == nil && ip.Is4()
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
				return false
			}
		}
	}
	return len(host) <= 253
}
