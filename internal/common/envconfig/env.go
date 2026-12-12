// Package envconfig 从进程环境读取 API 和 Worker 共用的配置。
package envconfig

import (
	"errors"
	"os"
	"strconv"

	"github.com/nico-hua/hooklane/database/postgres"
)

// Or 读取进程环境变量，未设置或为空时采用本地开发默认值。
func Or(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

// Postgres 校验连接所需的密码和端口，不在错误中包含配置原值。
func Postgres() (postgres.Config, error) {
	password := os.Getenv("POSTGRES_PASSWORD")
	if password == "" {
		return postgres.Config{}, errors.New("缺少 POSTGRES_PASSWORD")
	}
	port, err := strconv.ParseUint(Or("POSTGRES_PORT", "5432"), 10, 16)
	if err != nil || port == 0 {
		return postgres.Config{}, errors.New("POSTGRES_PORT 必须是 1 到 65535 之间的整数")
	}
	return postgres.Config{
		Host:     Or("POSTGRES_HOST", "127.0.0.1"),
		Port:     uint16(port),
		Database: Or("POSTGRES_DB", "hooklane"),
		User:     Or("POSTGRES_USER", "hooklane"),
		Password: password,
	}, nil
}
