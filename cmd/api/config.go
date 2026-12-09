package main

import (
	"encoding/base64"
	"errors"
	"os"
	"strconv"

	"github.com/nico-hua/hooklane/internal/postgres"
)

type config struct {
	httpAddr   string
	db         postgres.Config
	signingKey []byte
}

// loadConfig 读取 API 的进程环境，在创建连接池前校验必填密码和端口范围。
func loadConfig() (config, error) {
	password := os.Getenv("POSTGRES_PASSWORD")
	if password == "" {
		return config{}, errors.New("缺少 POSTGRES_PASSWORD")
	}
	port, err := strconv.ParseUint(envOr("POSTGRES_PORT", "5432"), 10, 16)
	if err != nil || port == 0 {
		return config{}, errors.New("POSTGRES_PORT 必须是 1 到 65535 之间的整数")
	}
	key, err := base64.StdEncoding.Strict().DecodeString(os.Getenv("JWT_SIGNING_KEY"))
	if err != nil || len(key) < 32 {
		return config{}, errors.New("JWT_SIGNING_KEY 必须为至少 32 字节随机密钥的 Base64 编码")
	}
	return config{
		signingKey: key,
		httpAddr:   envOr("HTTP_ADDR", "127.0.0.1:8080"),
		db: postgres.Config{
			Host:     envOr("POSTGRES_HOST", "127.0.0.1"),
			Port:     uint16(port),
			Database: envOr("POSTGRES_DB", "hooklane"),
			User:     envOr("POSTGRES_USER", "hooklane"),
			Password: password,
		},
	}, nil
}

// envOr 读取进程环境变量，未设置或为空时采用本地开发默认值。
func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
