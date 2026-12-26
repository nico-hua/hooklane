package main

import (
	"encoding/base64"
	"errors"
	"os"

	"github.com/nico-hua/hooklane/database/postgres"
	"github.com/nico-hua/hooklane/internal/common/envconfig"
	"github.com/nico-hua/hooklane/internal/endpoint_secrets"
	"github.com/nico-hua/hooklane/internal/queue"
	"github.com/nico-hua/hooklane/internal/tracing"
)

type config struct {
	tracing    tracing.Config
	httpAddr   string
	redis      queue.Config
	db         postgres.Config
	signingKey []byte
	secrets    *endpointsecrets.Service
}

// loadConfig 读取数据库配置、JWT 签名密钥和监听地址，并验证独立的端点加密主密钥。
func loadConfig() (config, error) {
	traceCfg, err := tracing.LoadConfig()
	if err != nil {
		return config{}, err
	}
	db, err := envconfig.Postgres()
	if err != nil {
		return config{}, err
	}
	redis, err := envconfig.Redis()
	if err != nil {
		return config{}, err
	}
	key, err := base64.StdEncoding.Strict().DecodeString(os.Getenv("JWT_SIGNING_KEY"))
	if err != nil || len(key) < 32 {
		return config{}, errors.New("JWT_SIGNING_KEY 必须为至少 32 字节随机密钥的 Base64 编码")
	}
	master := os.Getenv("ENDPOINT_ENCRYPTION_KEY")
	if master == base64.StdEncoding.EncodeToString(key) {
		return config{}, errors.New("ENDPOINT_ENCRYPTION_KEY 不得复用 JWT_SIGNING_KEY")
	}
	secrets, err := endpointsecrets.NewService(master)
	if err != nil {
		return config{}, err
	}
	return config{
		tracing:    traceCfg,
		secrets:    secrets,
		redis:      redis,
		signingKey: key,
		httpAddr:   envconfig.Or("HTTP_ADDR", "127.0.0.1:8080"),
		db:         db,
	}, nil
}
