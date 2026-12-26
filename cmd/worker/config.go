package main

import (
	"errors"
	"os"
	"strconv"
	"time"

	"github.com/nico-hua/hooklane/database/postgres"
	"github.com/nico-hua/hooklane/internal/circuitbreaker"
	"github.com/nico-hua/hooklane/internal/common/envconfig"
	"github.com/nico-hua/hooklane/internal/endpoint_secrets"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/tracing"
	"github.com/nico-hua/hooklane/internal/worker/cleanup"
	"github.com/nico-hua/hooklane/internal/worker/consumer"
	"github.com/nico-hua/hooklane/internal/worker/executor"
	"github.com/nico-hua/hooklane/internal/worker/producer"
	"github.com/nico-hua/hooklane/internal/worker/recovery"
	"github.com/nico-hua/hooklane/internal/worker/retry"
)

type config struct {
	tracing          tracing.Config
	metricsAddr      string
	secrets          *endpointsecrets.Service
	db               postgres.Config
	redis            queue.Config
	breaker          circuitbreaker.Config
	relay            producer.Config
	cleanup          cleanup.Config
	cleanupEnabled   bool
	recovery         recovery.Config
	retryPolicy      eventdeliveries.RetryPolicy
	retryScan        retry.Config
	relayEnabled     bool
	consumerEnabled  bool
	recoveryEnabled  bool
	concurrency      int
	organisationMax  int
	leaseDuration    time.Duration
	taskTimeout      time.Duration
	httpTimeout      time.Duration
	responseMaxBytes int
}

// loadConfig 读取 Worker 的数据库、队列和调度参数，启动时不依赖 Redis 在线或 API 签名密钥。
func loadConfig() (config, error) {
	traceCfg, err := tracing.LoadConfig()
	if err != nil {
		return config{}, err
	}
	db, err := envconfig.Postgres()
	if err != nil {
		return config{}, err
	}
	redisCfg, err := envconfig.Redis()
	if err != nil {
		return config{}, err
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
	relay.QueueHighWatermark, err = strconv.Atoi(envconfig.Or("OUTBOX_QUEUE_HIGH_WATERMARK", "200"))
	if err != nil {
		return config{}, errors.New("OUTBOX_QUEUE_HIGH_WATERMARK 必须是整数")
	}
	relay.QueueLowWatermark, err = strconv.Atoi(envconfig.Or("OUTBOX_QUEUE_LOW_WATERMARK", "100"))
	if err != nil {
		return config{}, errors.New("OUTBOX_QUEUE_LOW_WATERMARK 必须是整数")
	}
	if err := relay.Validate(); err != nil {
		return config{}, err
	}
	relayEnabled, err := strconv.ParseBool(envconfig.Or("OUTBOX_RELAY_ENABLED", "true"))
	if err != nil {
		return config{}, errors.New("OUTBOX_RELAY_ENABLED 必须是布尔值")
	}
	cleanupEnabled, err := strconv.ParseBool(envconfig.Or("OUTBOX_CLEANUP_ENABLED", "false"))
	if err != nil {
		return config{}, errors.New("OUTBOX_CLEANUP_ENABLED 必须是布尔值")
	}
	cleanupCfg, err := loadCleanupConfig()
	if err != nil {
		return config{}, err
	}
	consumerEnabled, err := strconv.ParseBool(envconfig.Or("DELIVERY_CONSUMER_ENABLED", "false"))
	if err != nil {
		return config{}, errors.New("DELIVERY_CONSUMER_ENABLED 必须是布尔值")
	}
	concurrency, err := strconv.Atoi(envconfig.Or("WORKER_CONCURRENCY", "10"))
	if err != nil {
		return config{}, errors.New("WORKER_CONCURRENCY 必须是整数")
	}
	organisationMax, err := strconv.ParseUint(envconfig.Or("ORGANISATION_MAX_CONCURRENCY", "5"), 10, 31)
	if err != nil || organisationMax == 0 {
		return config{}, errors.New("ORGANISATION_MAX_CONCURRENCY 必须是 1 到 2147483647 之间的整数")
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
	httpTimeout, err := time.ParseDuration(envconfig.Or("DELIVERY_HTTP_TIMEOUT", "10s"))
	if err != nil || httpTimeout < time.Millisecond || httpTimeout > timeout-executor.WriteReserve {
		return config{}, errors.New("DELIVERY_HTTP_TIMEOUT 至少为 1ms，且必须比任务超时至少短 1s")
	}
	responseMaxBytes, err := strconv.Atoi(envconfig.Or("DELIVERY_RESPONSE_MAX_BYTES", "4096"))
	if err != nil || responseMaxBytes < 1 || responseMaxBytes > 64<<10 {
		return config{}, errors.New("DELIVERY_RESPONSE_MAX_BYTES 必须在 1 到 65536 之间")
	}
	recoveryEnabled, err := strconv.ParseBool(envconfig.Or("DELIVERY_RECOVERY_ENABLED", "false"))
	if err != nil {
		return config{}, errors.New("DELIVERY_RECOVERY_ENABLED 必须是布尔值")
	}
	recoveryCfg, err := loadRecoveryConfig()
	if err != nil {
		return config{}, err
	}
	policy, scan, err := loadRetryConfig()
	if err != nil {
		return config{}, err
	}
	breaker, err := loadBreakerConfig(timeout)
	if err != nil {
		return config{}, err
	}
	var secrets *endpointsecrets.Service
	if consumerEnabled {
		secrets, err = endpointsecrets.NewService(os.Getenv("ENDPOINT_ENCRYPTION_KEY"))
		if err != nil {
			return config{}, err
		}
	}
	return config{
		tracing:          traceCfg,
		metricsAddr:      envconfig.Or("WORKER_METRICS_ADDR", "127.0.0.1:9091"),
		secrets:          secrets,
		db:               db,
		redis:            redisCfg,
		breaker:          breaker,
		relay:            relay,
		cleanup:          cleanupCfg,
		cleanupEnabled:   cleanupEnabled,
		recovery:         recoveryCfg,
		retryPolicy:      policy,
		retryScan:        scan,
		relayEnabled:     relayEnabled,
		consumerEnabled:  consumerEnabled,
		recoveryEnabled:  recoveryEnabled,
		concurrency:      concurrency,
		organisationMax:  int(organisationMax),
		leaseDuration:    lease,
		taskTimeout:      timeout,
		httpTimeout:      httpTimeout,
		responseMaxBytes: responseMaxBytes,
	}, nil
}

// loadCleanupConfig 默认开启预演。即使清理开关已打开，也需要明确关闭预演才能删除。
func loadCleanupConfig() (cleanup.Config, error) {
	var cfg cleanup.Config
	var err error
	cfg.DryRun, err = strconv.ParseBool(envconfig.Or("OUTBOX_CLEANUP_DRY_RUN", "true"))
	if err != nil {
		return cfg, errors.New("OUTBOX_CLEANUP_DRY_RUN 必须是布尔值")
	}
	cfg.Retention, err = time.ParseDuration(envconfig.Or("OUTBOX_RETENTION_DURATION", "168h"))
	if err != nil {
		return cfg, errors.New("OUTBOX_RETENTION_DURATION 必须是有效时长")
	}
	cfg.Interval, err = time.ParseDuration(envconfig.Or("OUTBOX_CLEANUP_INTERVAL", "1h"))
	if err != nil {
		return cfg, errors.New("OUTBOX_CLEANUP_INTERVAL 必须是有效时长")
	}
	cfg.BatchSize, err = strconv.Atoi(envconfig.Or("OUTBOX_CLEANUP_BATCH_SIZE", "500"))
	if err != nil {
		return cfg, errors.New("OUTBOX_CLEANUP_BATCH_SIZE 必须是整数")
	}
	cfg.MaxBatches, err = strconv.Atoi(envconfig.Or("OUTBOX_CLEANUP_MAX_BATCHES", "20"))
	if err != nil {
		return cfg, errors.New("OUTBOX_CLEANUP_MAX_BATCHES 必须是整数")
	}
	return cfg, cfg.Validate()
}

// loadBreakerConfig 探测租期覆盖完整任务超时，并为网络和回写预留五秒。
func loadBreakerConfig(timeout time.Duration) (circuitbreaker.Config, error) {
	cfg := circuitbreaker.Config{ProbeLease: timeout + 5*time.Second}
	var err error
	cfg.Window, err = time.ParseDuration(envconfig.Or("CIRCUIT_BREAKER_WINDOW", "60s"))
	if err != nil {
		return cfg, errors.New("CIRCUIT_BREAKER_WINDOW 必须是有效时长")
	}
	cfg.MinRequests, err = strconv.Atoi(envconfig.Or("CIRCUIT_BREAKER_MIN_REQUESTS", "20"))
	if err != nil {
		return cfg, errors.New("CIRCUIT_BREAKER_MIN_REQUESTS 必须为整数")
	}
	cfg.FailureThreshold, err = strconv.Atoi(envconfig.Or("CIRCUIT_BREAKER_FAILURE_THRESHOLD", "50"))
	if err != nil {
		return cfg, errors.New("CIRCUIT_BREAKER_FAILURE_THRESHOLD 必须为整数")
	}
	cfg.OpenDuration, err = time.ParseDuration(envconfig.Or("CIRCUIT_BREAKER_OPEN_DURATION", "30s"))
	if err != nil {
		return cfg, errors.New("CIRCUIT_BREAKER_OPEN_DURATION 必须是有效时长")
	}
	return cfg, cfg.Validate()
}

// loadRetryConfig 分别校验新失败的排期策略和已有排期的扫描配置，不回显环境变量原值。
func loadRetryConfig() (eventdeliveries.RetryPolicy, retry.Config, error) {
	policy := eventdeliveries.DefaultRetryPolicy()
	var scan retry.Config
	var err error
	policy.Enabled, err = strconv.ParseBool(envconfig.Or("DELIVERY_RETRY_ENABLED", strconv.FormatBool(policy.Enabled)))
	if err != nil {
		return policy, scan, errors.New("DELIVERY_RETRY_ENABLED 必须是布尔值")
	}
	policy.MaxRetries, err = strconv.Atoi(envconfig.Or("DELIVERY_MAX_RETRIES", strconv.Itoa(policy.MaxRetries)))
	if err != nil {
		return policy, scan, errors.New("DELIVERY_MAX_RETRIES 必须是整数")
	}
	policy.BaseDelay, err = time.ParseDuration(envconfig.Or("DELIVERY_RETRY_BASE_DELAY", policy.BaseDelay.String()))
	if err != nil {
		return policy, scan, errors.New("DELIVERY_RETRY_BASE_DELAY 必须是有效时长")
	}
	policy.MaxDelay, err = time.ParseDuration(envconfig.Or("DELIVERY_RETRY_MAX_DELAY", policy.MaxDelay.String()))
	if err != nil {
		return policy, scan, errors.New("DELIVERY_RETRY_MAX_DELAY 必须是有效时长")
	}
	if err := policy.Validate(); err != nil {
		return policy, scan, err
	}
	scan.Interval, err = time.ParseDuration(envconfig.Or("DELIVERY_RETRY_INTERVAL", "1s"))
	if err != nil {
		return policy, scan, errors.New("DELIVERY_RETRY_INTERVAL 必须是有效时长")
	}
	scan.BatchSize, err = strconv.Atoi(envconfig.Or("DELIVERY_RETRY_BATCH_SIZE", "50"))
	if err != nil {
		return policy, scan, errors.New("DELIVERY_RETRY_BATCH_SIZE 必须是整数")
	}
	return policy, scan, scan.Validate()
}

// loadRecoveryConfig 解析扫描周期、批量与已发布任务的检查阈值，启动时统一校验取值范围。
func loadRecoveryConfig() (recovery.Config, error) {
	interval, err := time.ParseDuration(envconfig.Or("DELIVERY_RECOVERY_INTERVAL", "10s"))
	if err != nil {
		return recovery.Config{}, errors.New("DELIVERY_RECOVERY_INTERVAL 必须是有效时长")
	}
	batchSize, err := strconv.Atoi(envconfig.Or("DELIVERY_RECOVERY_BATCH_SIZE", "50"))
	if err != nil {
		return recovery.Config{}, errors.New("DELIVERY_RECOVERY_BATCH_SIZE 必须是整数")
	}
	pendingTimeout, err := time.ParseDuration(envconfig.Or("DELIVERY_PENDING_TIMEOUT", "5m"))
	if err != nil {
		return recovery.Config{}, errors.New("DELIVERY_PENDING_TIMEOUT 必须是有效时长")
	}
	cfg := recovery.Config{Interval: interval, BatchSize: batchSize, PendingTimeout: pendingTimeout}
	return cfg, cfg.Validate()
}
