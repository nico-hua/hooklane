// Package httpapi 提供组织和项目 HTTP 接口共用的请求解析与超时控制。
package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgtype"
)

// WithTimeout 为一次请求内的数据库操作设置五秒期限，并继承客户端取消信号。
func WithTimeout(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	c.Request = c.Request.WithContext(ctx)
	c.Next()
}

// ReadInput 读取一个不超过 4096 字节的 UTF-8 JSON 请求体，遇到未知字段或多余内容时返回 false。
func ReadInput(c *gin.Context, dst any) bool {
	return ReadLimitedInput(c, dst, 4096)
}

// ReadLimitedInput 在调用接口的字节上限内解码一个 UTF-8 JSON 值。
func ReadLimitedInput(c *gin.Context, dst any, limit int64) bool {
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, limit))
	if err != nil || !utf8.Valid(body) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	return dec.Decode(dst) == nil && dec.Decode(new(any)) == io.EOF
}

// BearerToken 只从唯一的 Authorization 头提取凭据，缺失、重复或方案错误时返回空串。
func BearerToken(c *gin.Context) string {
	headers := c.Request.Header.Values("Authorization")
	if len(headers) != 1 {
		return ""
	}
	scheme, raw, ok := strings.Cut(headers[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return raw
}

// ParseUUID 解析带连字符的 UUID，调用方根据接口约定决定无效标识的响应。
func ParseUUID(raw string) (pgtype.UUID, bool) {
	var id pgtype.UUID
	if err := id.Scan(raw); err != nil || !strings.EqualFold(id.String(), raw) {
		return pgtype.UUID{}, false
	}
	return id, true
}
