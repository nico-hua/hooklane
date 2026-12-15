package ratelimit

import (
	_ "embed"

	"github.com/redis/go-redis/v9"
)

//go:embed token_bucket.lua
var bucketScript string

// 进程共用脚本摘要，Redis 脚本缓存缺失时由 go-redis 回退到 EVAL。
var tokenBucket = redis.NewScript(bucketScript)
