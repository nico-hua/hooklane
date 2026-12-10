package auth

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

const userIDKey = "hooklane.auth.userID"

// RequireAccessToken 使用服务的签发密钥创建验证中间件，供调用方挂载到受保护分组。
func (s *Service) RequireAccessToken() gin.HandlerFunc {
	return RequireAccessToken(s.key)
}

// UserID 读取 RequireAccessToken 已验证的用户身份，供受保护的路由使用。
func UserID(c *gin.Context) pgtype.UUID {
	return c.MustGet(userIDKey).(pgtype.UUID)
}

// RequireAccessToken 校验请求的 Bearer 令牌，将已验证的用户 UUID 传给后续处理函数。
func RequireAccessToken(key []byte) gin.HandlerFunc {
	parser := jwt.NewParser(jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	// 签名算法由解析器限定，密钥始终由服务端提供。
	keyFunc := func(_ *jwt.Token) (any, error) { return key, nil }
	// 每个请求独立解析声明，不将凭据写入响应或日志。
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		headers := c.Request.Header.Values("Authorization")
		if len(headers) != 1 {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": "invalid_token"})
			return
		}
		scheme, raw, ok := strings.Cut(headers[0], " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || raw == "" || len(raw) > 4096 {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": "invalid_token"})
			return
		}
		var claims jwt.RegisteredClaims
		_, err := parser.ParseWithClaims(raw, &claims, keyFunc)
		if err != nil {
			code := "invalid_token"
			if errors.Is(err, jwt.ErrTokenExpired) {
				code = "token_expired"
			}
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": code})
			return
		}
		var id pgtype.UUID
		if err := id.Scan(claims.Subject); err != nil || !strings.EqualFold(claims.Subject, id.String()) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": "invalid_token"})
			return
		}
		c.Set(userIDKey, id)
		c.Next()
	}
}
