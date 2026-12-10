// Package postgres 负责创建 Hooklane 的 PostgreSQL 连接池。
package postgres

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Config 保存数据库地址和访问凭据，包含密码，应避免记录整个结构体。
type Config struct {
	Host     string
	Port     uint16
	Database string
	User     string
	Password string
}

// OpenPool 根据配置创建共享连接池，首次查询时建连，调用方负责关闭。
func OpenPool(ctx context.Context, cfg Config) (*pgxpool.Pool, error) {
	params := url.Values{
		"dbname":          {cfg.Database},
		"sslmode":         {"disable"},
		"connect_timeout": {"2"},
		"pool_max_conns":  {"8"},
	}
	address := url.URL{
		Scheme:   "postgres",
		Host:     net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port))),
		User:     url.UserPassword(cfg.User, cfg.Password),
		RawQuery: params.Encode(),
	}
	pool, err := pgxpool.New(ctx, address.String())
	if err != nil {
		// 驱动配置错误可能包含连接参数，只向日志层返回安全描述。
		return nil, errors.New("无法初始化 PostgreSQL 连接池，请检查数据库配置")
	}
	return pool, nil
}
