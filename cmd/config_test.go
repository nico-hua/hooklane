package main

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
)

// TestLoadConfig 验证默认值和显式覆盖值，包括宿主机与容器的数据库主机名。
func TestLoadConfig(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	t.Setenv("JWT_SIGNING_KEY", base64.StdEncoding.EncodeToString(key))
	rand.Read(key)
	t.Setenv("ENDPOINT_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(key))
	for _, key := range []string{"HTTP_ADDR", "POSTGRES_HOST", "POSTGRES_PORT", "POSTGRES_DB", "POSTGRES_USER", "REDIS_ADDR", "REDIS_DB", "REDIS_PASSWORD"} {
		t.Setenv(key, "")
	}
	t.Setenv("POSTGRES_PASSWORD", "test-only")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.redis.Addr != "localhost:6379" || cfg.redis.DB != 0 || cfg.httpAddr != "127.0.0.1:8080" || cfg.db.Host != "127.0.0.1" || cfg.db.Port != 5432 ||
		cfg.db.Database != "hooklane" || cfg.db.User != "hooklane" || cfg.db.Password != "test-only" {
		t.Fatal("默认配置或密码读取异常")
	}
	t.Setenv("HTTP_ADDR", ":8081")
	t.Setenv("REDIS_ADDR", "redis:6379")
	t.Setenv("REDIS_DB", "4")
	t.Setenv("POSTGRES_HOST", "postgres")
	t.Setenv("POSTGRES_PORT", "65535")
	t.Setenv("POSTGRES_DB", "test_db")
	t.Setenv("POSTGRES_USER", "test_user")
	cfg, err = loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.redis.Addr != "redis:6379" || cfg.redis.DB != 4 || cfg.httpAddr != ":8081" || cfg.db.Host != "postgres" || cfg.db.Port != 65535 ||
		cfg.db.Database != "test_db" || cfg.db.User != "test_user" {
		t.Fatal("显式环境配置未生效")
	}
}

// TestEndpointMasterKey 校验 API 必须配置独立的 32 字节主密钥，错误不得回显凭据。
func TestEndpointMasterKey(t *testing.T) {
	t.Setenv("POSTGRES_PASSWORD", "test-only")
	t.Setenv("POSTGRES_PORT", "5432")
	jwt := base64.StdEncoding.EncodeToString(make([]byte, 32))
	t.Setenv("JWT_SIGNING_KEY", jwt)
	for _, value := range []string{"", "not-base64", jwt, base64.StdEncoding.EncodeToString(make([]byte, 33))} {
		t.Setenv("ENDPOINT_ENCRYPTION_KEY", value)
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "ENDPOINT_ENCRYPTION_KEY") || value != "" && strings.Contains(err.Error(), value) {
			t.Fatal("无效主密钥应阻止 API 启动并返回脱敏错误")
		}
	}
}

// TestInvalidSigningKey 验证缺失、编码错误或不足 32 字节的密钥不能启动 API。
func TestInvalidSigningKey(t *testing.T) {
	t.Setenv("POSTGRES_PASSWORD", "test-only")
	t.Setenv("POSTGRES_PORT", "5432")
	t.Setenv("ENDPOINT_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	for _, key := range []string{"", "not-base64", base64.StdEncoding.EncodeToString(make([]byte, 31))} {
		t.Setenv("JWT_SIGNING_KEY", key)
		if _, err := loadConfig(); err == nil {
			t.Fatal("不合格的 JWT 密钥被接受")
		}
	}
}

// TestLoadConfigInvalid 验证缺失密码和无效端口会阻止启动，错误仅包含配置项说明。
func TestLoadConfigInvalid(t *testing.T) {
	t.Setenv("POSTGRES_PASSWORD", "")
	if _, err := loadConfig(); err == nil || err.Error() != "缺少 POSTGRES_PASSWORD" {
		t.Fatal("缺失密码时应返回配置错误")
	}
	t.Setenv("POSTGRES_PASSWORD", "test-only")
	for _, port := range []string{"0", "-1", "65536", "invalid"} {
		t.Setenv("POSTGRES_PORT", port)
		if _, err := loadConfig(); err == nil || err.Error() != "POSTGRES_PORT 必须是 1 到 65535 之间的整数" {
			t.Errorf("无效端口 %q 应返回配置错误", port)
		}
	}
}
