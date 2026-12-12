package apikeys

import (
	"log/slog"

	"github.com/gin-gonic/gin"
	"github.com/nico-hua/hooklane/internal/common/httpapi"
)

const identityKey = "hooklane.apiKey.identity"

// CurrentIdentity 读取密钥中间件验证过的密钥 ID 和项目 ID。
func CurrentIdentity(c *gin.Context) Identity {
	return c.MustGet(identityKey).(Identity)
}

// RequireAPIKey 为外部事件接入验证项目密钥，拒绝 JWT 及其他凭据。
func (s *Service) RequireAPIKey(logger *slog.Logger) gin.HandlerFunc {
	// 鉴权结果只在本次请求内有效，数据库不可用时返回服务端错误。
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		raw := httpapi.BearerToken(c)
		identity, err := s.authenticate(c.Request.Context(), raw)
		if err != nil {
			c.Abort()
			httpapi.WriteError(c, logger, "项目密钥认证失败", err, keyErrors)
			return
		}
		c.Set(identityKey, identity)
		c.Next()
	}
}
