package postgres

import (
	"testing"
	"time"
)

// TestOpenPool 验证按参数配置连接池，包括主机、特殊字符凭据和按需建连行为。
func TestOpenPool(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "postgres"} {
		cfg := Config{Host: host, Port: 15432, User: "test@user", Password: "test:/?#%", Database: "db/name"}
		pool, err := OpenPool(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		got := pool.Config()
		pool.Close()
		conn := got.ConnConfig
		if conn.Host != host || conn.Port != cfg.Port || conn.User != cfg.User ||
			conn.Password != cfg.Password || conn.Database != cfg.Database {
			t.Fatal("连接参数与传入配置不一致")
		}
		if got.MaxConns != 8 || conn.ConnectTimeout != 2*time.Second || conn.TLSConfig != nil {
			t.Fatal("连接池上限、连接超时或本地 TLS 配置不符")
		}
	}
}

// TestOpenPoolConfigError 验证驱动拒绝配置时只返回安全描述，不暴露连接串。
func TestOpenPoolConfigError(t *testing.T) {
	t.Setenv("PGTARGETSESSIONATTRS", "invalid")
	cfg := Config{Host: "postgres", Port: 5432, User: "test", Password: "test-only", Database: "test"}
	pool, err := OpenPool(t.Context(), cfg)
	if pool != nil {
		pool.Close()
		t.Fatal("驱动配置无效时仍然创建了连接池")
	}
	if err == nil || err.Error() != "无法初始化 PostgreSQL 连接池，请检查数据库配置" {
		t.Fatal("驱动配置错误未返回预期的脱敏描述")
	}
}
