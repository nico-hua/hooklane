package main

import (
	"strings"
	"testing"
	"time"

	"github.com/nico-hua/hooklane/internal/outbox"
)

// workerEnv 隔离宿主机环境变量，验证 Worker 仅凭数据库密码即可加载默认值。
func workerEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"POSTGRES_HOST", "POSTGRES_PORT", "JWT_SIGNING_KEY", "REDIS_ADDR", "REDIS_DB", "REDIS_PASSWORD",
		"OUTBOX_POLL_INTERVAL", "OUTBOX_BATCH_SIZE", "OUTBOX_LEASE_DURATION",
		"OUTBOX_PUBLISH_CONCURRENCY", "OUTBOX_PUBLISH_TIMEOUT",
	} {
		t.Setenv(name, "")
	}
	t.Setenv("POSTGRES_PASSWORD", "test-only")
}

// TestLoadConfig 验证默认配置、容器主机名及显式覆盖的 Redis 和 Relay 参数。
func TestLoadConfig(t *testing.T) {
	workerEnv(t)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.db.Host != "127.0.0.1" || cfg.db.Port != 5432 || cfg.db.Password != "test-only" ||
		cfg.redis.Addr != "localhost:6379" || cfg.redis.DB != 0 || cfg.redis.Password != "" {
		t.Fatal("数据库或队列默认配置错误")
	}
	if cfg.relay != (outbox.Config{
		PollInterval: time.Second, BatchSize: 50, LeaseDuration: 30 * time.Second,
		PublishConcurrency: 5, PublishTimeout: 3 * time.Second,
	}) {
		t.Fatal("Relay 默认配置错误")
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
	cfg, err = loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.db.Host != "postgres" || cfg.db.Port != 5433 ||
		cfg.redis.Addr != "redis:6379" || cfg.redis.DB != 2 || cfg.redis.Password != " test-only " {
		t.Fatal("数据库或队列配置未生效")
	}
	if cfg.relay != (outbox.Config{
		PollInterval: 500 * time.Millisecond, BatchSize: 10, LeaseDuration: 10 * time.Second,
		PublishConcurrency: 2, PublishTimeout: time.Second,
	}) {
		t.Fatal("Relay 配置未生效")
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
		{"REDIS_DB", "-1"}, {"REDIS_DB", "secret"},
		{"OUTBOX_POLL_INTERVAL", "secret"}, {"OUTBOX_BATCH_SIZE", "secret"},
		{"OUTBOX_LEASE_DURATION", "secret"}, {"OUTBOX_LEASE_DURATION", "3s"},
		{"OUTBOX_PUBLISH_CONCURRENCY", "secret"}, {"OUTBOX_PUBLISH_TIMEOUT", "secret"},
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

// TestValidRedisAddr 验证宿主机、容器网络、IPv4 和 IPv6 地址均可离线校验。
func TestValidRedisAddr(t *testing.T) {
	for _, addr := range []string{"localhost:6379", "redis:6379", "127.0.0.1:6379", "[::1]:6379"} {
		if !validRedisAddr(addr) {
			t.Errorf("合法 Redis 地址 %s 被拒绝", addr)
		}
	}
}
