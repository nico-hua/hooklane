// Package health 提供 API 的存活和数据库就绪检查。
package health

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

type rowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type probes struct {
	db     rowQuerier
	logger *slog.Logger
}

// RegisterRoutes 向调用方的路由器注册健康检查，共享连接池由调用方管理。
func RegisterRoutes(router gin.IRoutes, db rowQuerier, logger *slog.Logger) {
	p := probes{db: db, logger: logger}
	router.GET("/livez", live)
	router.GET("/readyz", p.ready)
}

// live 报告 HTTP 进程存活。
func live(c *gin.Context) {
	c.Status(http.StatusOK)
}

// ready 在请求的两秒预算内获取连接并查询，失败时仅记录错误类别。
func (p probes) ready(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	var value int
	err := p.db.QueryRow(ctx, "SELECT 1").Scan(&value)
	if err != nil || value != 1 {
		reason := "unexpected_result"
		if ctx.Err() != nil {
			reason = ctx.Err().Error()
		} else if err != nil {
			reason = "query_failed"
		}
		p.logger.WarnContext(ctx, "数据库就绪检查失败", "reason", reason)
		c.JSON(http.StatusServiceUnavailable, gin.H{"code": "database_unavailable"})
		return
	}
	c.Status(http.StatusOK)
}
