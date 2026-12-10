package httpapi

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
)

// ErrorMapping 描述模块业务错误对应的公开 HTTP 状态码和错误码。
type ErrorMapping struct {
	Err    error
	Status int
	Code   string
}

// WriteError 匹配模块声明的业务错误；未知错误仅记录路由，避免暴露数据库信息。
func WriteError(c *gin.Context, logger *slog.Logger, operation string, err error, mappings []ErrorMapping) {
	for _, mapping := range mappings {
		if errors.Is(err, mapping.Err) {
			c.JSON(mapping.Status, gin.H{"code": mapping.Code, "message": mapping.Err.Error()})
			return
		}
	}
	logger.ErrorContext(c.Request.Context(), operation, "route", c.FullPath())
	c.JSON(http.StatusInternalServerError, gin.H{"code": "internal_error"})
}
