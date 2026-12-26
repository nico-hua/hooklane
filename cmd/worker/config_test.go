package main

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/nico-hua/hooklane/internal/worker/cleanup"
	"github.com/nico-hua/hooklane/internal/worker/producer"
	"github.com/nico-hua/hooklane/internal/worker/recovery"
)

// workerEnv 隔离宿主机环境变量，验证 Worker 仅凭数据库密码即可加载默认值。
func workerEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"WORKER_METRICS_ADDR", "POSTGRES_HOST", "POSTGRES_PORT", "JWT_SIGNING_KEY", "ENDPOINT_ENCRYPTION_KEY", "REDIS_ADDR", "REDIS_DB", "REDIS_PASSWORD",
		"OUTBOX_POLL_INTERVAL", "OUTBOX_BATCH_SIZE", "OUTBOX_LEASE_DURATION",
		"OUTBOX_PUBLISH_CONCURRENCY", "OUTBOX_PUBLISH_TIMEOUT",
		"OUTBOX_QUEUE_HIGH_WATERMARK", "OUTBOX_QUEUE_LOW_WATERMARK",
		"OUTBOX_CLEANUP_ENABLED", "OUTBOX_CLEANUP_DRY_RUN", "OUTBOX_RETENTION_DURATION",
		"OUTBOX_CLEANUP_INTERVAL", "OUTBOX_CLEANUP_BATCH_SIZE", "OUTBOX_CLEANUP_MAX_BATCHES",
		"OUTBOX_RELAY_ENABLED", "DELIVERY_CONSUMER_ENABLED", "WORKER_CONCURRENCY", "ORGANISATION_MAX_CONCURRENCY",
		"DELIVERY_LEASE_DURATION", "DELIVERY_TASK_TIMEOUT",
		"DELIVERY_HTTP_TIMEOUT", "DELIVERY_RESPONSE_MAX_BYTES",
		"DELIVERY_RETRY_ENABLED", "DELIVERY_MAX_RETRIES", "DELIVERY_RETRY_BASE_DELAY",
		"DELIVERY_RETRY_MAX_DELAY", "DELIVERY_RETRY_INTERVAL", "DELIVERY_RETRY_BATCH_SIZE",
		"DELIVERY_RECOVERY_ENABLED", "DELIVERY_RECOVERY_INTERVAL",
		"DELIVERY_RECOVERY_BATCH_SIZE", "DELIVERY_PENDING_TIMEOUT",
		"CIRCUIT_BREAKER_WINDOW", "CIRCUIT_BREAKER_MIN_REQUESTS", "CIRCUIT_BREAKER_FAILURE_THRESHOLD", "CIRCUIT_BREAKER_OPEN_DURATION",
	} {
		t.Setenv(name, "")
	}
	t.Setenv("POSTGRES_PASSWORD", "test-only")
}

// enableConsumer 为测试消费者临时生成独立主密钥。
func enableConsumer(t *testing.T) {
	t.Helper()
	key := make([]byte, 32)
	rand.Read(key)
	t.Setenv("ENDPOINT_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(key))
	t.Setenv("DELIVERY_CONSUMER_ENABLED", "true")
}

// TestConsumerMasterKey 验证仅发布时无需主密钥，启用消费后配置缺失或无效必须拒绝启动。
func TestConsumerMasterKey(t *testing.T) {
	workerEnv(t)
	for _, value := range []string{"", "invalid"} {
		t.Setenv("ENDPOINT_ENCRYPTION_KEY", value)
		t.Setenv("DELIVERY_CONSUMER_ENABLED", "false")
		if _, err := loadConfig(); err != nil {
			t.Fatal(err)
		}
		t.Setenv("DELIVERY_CONSUMER_ENABLED", "true")
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "ENDPOINT_ENCRYPTION_KEY") {
			t.Fatal("消费者未拒绝无效主密钥")
		}
	}
}

// TestLoadConfig 验证 Worker 默认只发布，并且消费参数可独立于发布参数设置。
func TestLoadConfig(t *testing.T) {
	workerEnv(t)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.metricsAddr != "127.0.0.1:9091" {
		t.Fatal("指标默认地址必须仅供本地访问")
	}
	if cfg.db.Host != "127.0.0.1" || cfg.db.Port != 5432 || cfg.db.Password != "test-only" ||
		cfg.redis.Addr != "localhost:6379" || cfg.redis.DB != 0 || cfg.redis.Password != "" {
		t.Fatal("数据库或队列默认配置错误")
	}
	if cfg.breaker.Window != time.Minute || cfg.breaker.MinRequests != 20 || cfg.breaker.FailureThreshold != 50 ||
		cfg.breaker.OpenDuration != 30*time.Second || cfg.breaker.ProbeLease <= cfg.taskTimeout {
		t.Fatal("熔断默认策略错误")
	}
	if cfg.relay != (producer.Config{
		PollInterval: time.Second, BatchSize: 50, LeaseDuration: 30 * time.Second,
		PublishConcurrency: 5, PublishTimeout: 3 * time.Second,
		QueueHighWatermark: 200, QueueLowWatermark: 100,
	}) {
		t.Fatal("Relay 默认配置错误")
	}
	if !cfg.relayEnabled || cfg.consumerEnabled || cfg.concurrency != 10 || cfg.organisationMax != 5 ||
		cfg.leaseDuration != 30*time.Second || cfg.taskTimeout != 15*time.Second ||
		cfg.httpTimeout != 10*time.Second || cfg.responseMaxBytes != 4096 {
		t.Fatal("Worker 默认开关或消费配置错误")
	}
	if cfg.recoveryEnabled || cfg.recovery != (recovery.Config{
		Interval: 10 * time.Second, BatchSize: 50, PendingTimeout: 5 * time.Minute,
	}) {
		t.Fatal("故障恢复默认开关或配置错误")
	}

	t.Setenv("POSTGRES_HOST", "postgres")
	t.Setenv("POSTGRES_PORT", "5433")
	t.Setenv("REDIS_ADDR", "redis:6379")
	t.Setenv("REDIS_PASSWORD", " test-only ")
	t.Setenv("REDIS_DB", "2")
	t.Setenv("OUTBOX_POLL_INTERVAL", "500ms")
	t.Setenv("OUTBOX_BATCH_SIZE", "10")
	t.Setenv("OUTBOX_LEASE_DURATION", "10s")
	t.Setenv("OUTBOX_PUBLISH_CONCURRENCY", "2")
	t.Setenv("OUTBOX_PUBLISH_TIMEOUT", "1s")
	t.Setenv("OUTBOX_QUEUE_HIGH_WATERMARK", "7")
	t.Setenv("OUTBOX_QUEUE_LOW_WATERMARK", "0")
	t.Setenv("OUTBOX_RELAY_ENABLED", "false")
	enableConsumer(t)
	t.Setenv("WORKER_CONCURRENCY", "7")
	t.Setenv("ORGANISATION_MAX_CONCURRENCY", "15")
	t.Setenv("CIRCUIT_BREAKER_WINDOW", "90s")
	t.Setenv("CIRCUIT_BREAKER_MIN_REQUESTS", "25")
	t.Setenv("CIRCUIT_BREAKER_FAILURE_THRESHOLD", "60")
	t.Setenv("CIRCUIT_BREAKER_OPEN_DURATION", "8s")
	t.Setenv("DELIVERY_LEASE_DURATION", "16s")
	t.Setenv("DELIVERY_TASK_TIMEOUT", "11s")
	t.Setenv("DELIVERY_HTTP_TIMEOUT", "9s")
	t.Setenv("DELIVERY_RESPONSE_MAX_BYTES", "512")
	cfg, err = loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.metricsAddr != "127.0.0.1:9091" {
		t.Fatal("指标默认地址必须仅供本地访问")
	}
	if cfg.db.Host != "postgres" || cfg.db.Port != 5433 ||
		cfg.redis.Addr != "redis:6379" || cfg.redis.DB != 2 || cfg.redis.Password != " test-only " {
		t.Fatal("数据库或队列配置未生效")
	}
	if cfg.relay != (producer.Config{
		PollInterval: 500 * time.Millisecond, BatchSize: 10, LeaseDuration: 10 * time.Second,
		PublishConcurrency: 2, PublishTimeout: time.Second,
		QueueHighWatermark: 7, QueueLowWatermark: 0,
	}) {
		t.Fatal("Relay 配置未生效")
	}
	if cfg.breaker.Window != 90*time.Second || cfg.breaker.MinRequests != 25 || cfg.breaker.FailureThreshold != 60 || cfg.breaker.OpenDuration != 8*time.Second || cfg.breaker.ProbeLease <= cfg.taskTimeout {
		t.Fatal("熔断自定义配置错误")
	}
	if cfg.relayEnabled || !cfg.consumerEnabled || cfg.concurrency != 7 || cfg.organisationMax != 15 ||
		cfg.leaseDuration != 16*time.Second || cfg.taskTimeout != 11*time.Second ||
		cfg.httpTimeout != 9*time.Second || cfg.responseMaxBytes != 512 {
		t.Fatal("消费者独立运行配置未生效")
	}
}

// TestRetryConfig 验证重试默认值及关闭新排期时独立的扫描配置。
func TestRetryConfig(t *testing.T) {
	workerEnv(t)
	cfg, err := loadConfig()
	if err != nil || cfg.consumerEnabled || !cfg.retryPolicy.Enabled || cfg.retryPolicy.MaxRetries != 5 ||
		cfg.retryPolicy.BaseDelay != 10*time.Second || cfg.retryPolicy.MaxDelay != 30*time.Minute ||
		cfg.retryScan.Interval != time.Second || cfg.retryScan.BatchSize != 50 {
		t.Fatalf("重试默认值错误，配置加载错误 %v", err)
	}
	enableConsumer(t)
	t.Setenv("DELIVERY_RETRY_ENABLED", "false")
	t.Setenv("DELIVERY_MAX_RETRIES", "2")
	t.Setenv("DELIVERY_RETRY_BASE_DELAY", "1s")
	t.Setenv("DELIVERY_RETRY_MAX_DELAY", "4m")
	t.Setenv("DELIVERY_RETRY_INTERVAL", "2s")
	t.Setenv("DELIVERY_RETRY_BATCH_SIZE", "8")
	cfg, err = loadConfig()
	if err != nil || !cfg.consumerEnabled || cfg.retryPolicy.Enabled || cfg.retryPolicy.MaxRetries != 2 ||
		cfg.retryPolicy.BaseDelay != time.Second || cfg.retryPolicy.MaxDelay != 4*time.Minute ||
		cfg.retryScan.Interval != 2*time.Second || cfg.retryScan.BatchSize != 8 {
		t.Fatalf("重试配置覆盖失败，配置加载错误 %v", err)
	}
}

// TestCleanupConfig 验证默认不开启，独立启用时仍需明确关闭预演才能进行删除。
func TestCleanupConfig(t *testing.T) {
	workerEnv(t)
	cfg, err := loadConfig()
	if err != nil || cfg.cleanupEnabled || cfg.cleanup != (cleanup.Config{
		DryRun: true, Retention: 168 * time.Hour, Interval: time.Hour, BatchSize: 500, MaxBatches: 20,
	}) {
		t.Fatalf("清理默认配置错误 %v", err)
	}
	t.Setenv("OUTBOX_RELAY_ENABLED", "false")
	t.Setenv("OUTBOX_CLEANUP_ENABLED", "true")
	cfg, err = loadConfig()
	if err != nil || !cfg.cleanupEnabled || !cfg.cleanup.DryRun || cfg.consumerEnabled || cfg.relayEnabled || cfg.recoveryEnabled {
		t.Fatal("仅启用清理时应默认预演")
	}
	t.Setenv("OUTBOX_CLEANUP_DRY_RUN", "false")
	t.Setenv("OUTBOX_RETENTION_DURATION", "48h")
	t.Setenv("OUTBOX_CLEANUP_INTERVAL", "30m")
	t.Setenv("OUTBOX_CLEANUP_BATCH_SIZE", "8")
	t.Setenv("OUTBOX_CLEANUP_MAX_BATCHES", "3")
	cfg, err = loadConfig()
	if err != nil || cfg.cleanup != (cleanup.Config{
		Retention: 48 * time.Hour, Interval: 30 * time.Minute, BatchSize: 8, MaxBatches: 3,
	}) {
		t.Fatalf("自定义清理参数未生效 %v", err)
	}
}

// TestRecoveryConfig 验证故障恢复可以独立配置，扫描批量和时间阈值不受发布参数影响。
func TestRecoveryConfig(t *testing.T) {
	workerEnv(t)
	t.Setenv("OUTBOX_RELAY_ENABLED", "false")
	t.Setenv("DELIVERY_RECOVERY_ENABLED", "true")
	t.Setenv("DELIVERY_RECOVERY_INTERVAL", "2s")
	t.Setenv("DELIVERY_RECOVERY_BATCH_SIZE", "23")
	t.Setenv("DELIVERY_PENDING_TIMEOUT", "15m")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.relayEnabled || cfg.consumerEnabled || !cfg.recoveryEnabled || cfg.recovery != (recovery.Config{
		Interval: 2 * time.Second, BatchSize: 23, PendingTimeout: 15 * time.Minute,
	}) {
		t.Fatal("独立运行故障恢复的配置未生效")
	}
}

// TestLoadConfigInvalid 验证非法格式、超时与租约不匹配均会阻止启动，错误不回显敏感配置。
func TestLoadConfigInvalid(t *testing.T) {
	workerEnv(t)
	t.Setenv("REDIS_PASSWORD", "secret")
	for _, tc := range []struct{ name, value string }{
		{"POSTGRES_PASSWORD", ""}, {"POSTGRES_PORT", "0"},
		{"REDIS_ADDR", "secret@redis:6379"}, {"REDIS_ADDR", "redis"}, {"REDIS_ADDR", ":6379"},
		{"REDIS_ADDR", "redis:0"}, {"REDIS_ADDR", "redis:65536"}, {"REDIS_ADDR", "257.0.0.1:6379"},
		{"CIRCUIT_BREAKER_WINDOW", "500ms"}, {"CIRCUIT_BREAKER_WINDOW", "secret"}, {"CIRCUIT_BREAKER_MIN_REQUESTS", "0"},
		{"CIRCUIT_BREAKER_MIN_REQUESTS", "secret"}, {"CIRCUIT_BREAKER_FAILURE_THRESHOLD", "101"}, {"CIRCUIT_BREAKER_FAILURE_THRESHOLD", "secret"},
		{"CIRCUIT_BREAKER_OPEN_DURATION", "0s"}, {"CIRCUIT_BREAKER_OPEN_DURATION", "secret"},
		{"REDIS_DB", "-1"}, {"REDIS_DB", "secret"},
		{"OUTBOX_POLL_INTERVAL", "secret"}, {"OUTBOX_BATCH_SIZE", "secret"},
		{"OUTBOX_LEASE_DURATION", "secret"}, {"OUTBOX_LEASE_DURATION", "3s"},
		{"OUTBOX_PUBLISH_CONCURRENCY", "secret"}, {"OUTBOX_PUBLISH_TIMEOUT", "secret"},
		{"OUTBOX_QUEUE_HIGH_WATERMARK", "secret"}, {"OUTBOX_QUEUE_LOW_WATERMARK", "secret"},
		{"OUTBOX_QUEUE_HIGH_WATERMARK", "0"}, {"OUTBOX_QUEUE_LOW_WATERMARK", "-1"},
		{"OUTBOX_QUEUE_HIGH_WATERMARK", "100"}, {"OUTBOX_QUEUE_LOW_WATERMARK", "201"},
		{"OUTBOX_CLEANUP_ENABLED", "secret"}, {"OUTBOX_CLEANUP_DRY_RUN", "secret"},
		{"OUTBOX_RETENTION_DURATION", "secret"}, {"OUTBOX_RETENTION_DURATION", "0s"},
		{"OUTBOX_CLEANUP_INTERVAL", "secret"}, {"OUTBOX_CLEANUP_INTERVAL", "0s"},
		{"OUTBOX_CLEANUP_BATCH_SIZE", "secret"}, {"OUTBOX_CLEANUP_BATCH_SIZE", "0"},
		{"OUTBOX_CLEANUP_MAX_BATCHES", "secret"}, {"OUTBOX_CLEANUP_MAX_BATCHES", "0"},
		{"OUTBOX_RELAY_ENABLED", "secret"}, {"DELIVERY_CONSUMER_ENABLED", "secret"},
		{"ORGANISATION_MAX_CONCURRENCY", "secret"}, {"ORGANISATION_MAX_CONCURRENCY", "-1"},
		{"ORGANISATION_MAX_CONCURRENCY", "0"}, {"ORGANISATION_MAX_CONCURRENCY", "2147483648"},
		{"WORKER_CONCURRENCY", "secret"}, {"WORKER_CONCURRENCY", "0"}, {"WORKER_CONCURRENCY", "129"},
		{"DELIVERY_TASK_TIMEOUT", "secret"}, {"DELIVERY_TASK_TIMEOUT", "0s"},
		{"DELIVERY_HTTP_TIMEOUT", "secret"}, {"DELIVERY_HTTP_TIMEOUT", "0s"},
		{"DELIVERY_HTTP_TIMEOUT", "15s"}, {"DELIVERY_HTTP_TIMEOUT", "14001ms"},
		{"DELIVERY_RESPONSE_MAX_BYTES", "secret"}, {"DELIVERY_RESPONSE_MAX_BYTES", "0"},
		{"DELIVERY_RESPONSE_MAX_BYTES", "65537"},
		{"DELIVERY_RETRY_ENABLED", "secret"}, {"DELIVERY_MAX_RETRIES", "secret"},
		{"DELIVERY_MAX_RETRIES", "-1"}, {"DELIVERY_MAX_RETRIES", "2147483647"},
		{"DELIVERY_RETRY_BASE_DELAY", "secret"}, {"DELIVERY_RETRY_BASE_DELAY", "0s"},
		{"DELIVERY_RETRY_MAX_DELAY", "secret"}, {"DELIVERY_RETRY_MAX_DELAY", "9s"},
		{"DELIVERY_RETRY_INTERVAL", "secret"}, {"DELIVERY_RETRY_INTERVAL", "0s"},
		{"DELIVERY_RETRY_BATCH_SIZE", "secret"}, {"DELIVERY_RETRY_BATCH_SIZE", "501"},
		{"DELIVERY_LEASE_DURATION", "secret"}, {"DELIVERY_LEASE_DURATION", "15s"},
		{"DELIVERY_LEASE_DURATION", "19999ms"}, {"DELIVERY_LEASE_DURATION", "25h"},
		{"DELIVERY_RECOVERY_ENABLED", "secret"},
		{"DELIVERY_RECOVERY_INTERVAL", "secret"}, {"DELIVERY_RECOVERY_INTERVAL", "0s"},
		{"DELIVERY_RECOVERY_BATCH_SIZE", "secret"}, {"DELIVERY_RECOVERY_BATCH_SIZE", "501"},
		{"DELIVERY_PENDING_TIMEOUT", "secret"}, {"DELIVERY_PENDING_TIMEOUT", "-1s"},
	} {
		// 子测试结束时恢复环境，避免前一项错误掩盖下一项校验。
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.name, tc.value)
			_, err := loadConfig()
			if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "test-only") {
				t.Fatal("配置校验未生效或错误信息泄露原值")
			}
		})
	}
}
