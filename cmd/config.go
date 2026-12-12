package main

import (
	"encoding/base64"
	"errors"
	"os"

	"github.com/nico-hua/hooklane/database/postgres"
	"github.com/nico-hua/hooklane/internal/common/envconfig"
)

type config struct {
	httpAddr   string
	db         postgres.Config
	signingKey []byte
}

// loadConfig 读取共用的数据库配置及 API 专用的签名密钥和监听地址。
func loadConfig() (config, error) {
	db, err := envconfig.Postgres()
	if err != nil {
		return config{}, err
	}
	key, err := base64.StdEncoding.Strict().DecodeString(os.Getenv("JWT_SIGNING_KEY"))
	if err != nil || len(key) < 32 {
		return config{}, errors.New("JWT_SIGNING_KEY 必须为至少 32 字节随机密钥的 Base64 编码")
	}
	return config{
		signingKey: key,
		httpAddr:   envconfig.Or("HTTP_ADDR", "127.0.0.1:8080"),
		db:         db,
	}, nil
}
