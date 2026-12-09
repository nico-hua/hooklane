package auth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgtype"
)

type handler struct {
	service *Service
	logger  *slog.Logger
}

// RegisterRoutes 注册用户认证接口，仅当前用户查询需要 Bearer 令牌。
func RegisterRoutes(router gin.IRoutes, service *Service, logger *slog.Logger) {
	h := handler{service: service, logger: logger}
	router.POST("/v1/auth/register", h.register)
	router.POST("/v1/auth/login", h.login)
	router.GET("/v1/auth/me", RequireAccessToken(service.key), h.me)
}

// me 使用中间件提供的身份读取当前用户，数据库不可用时走服务端错误响应。
func (h handler) me(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	user, err := h.service.CurrentUser(ctx, c.MustGet(userIDKey).(pgtype.UUID))
	if errors.Is(err, errUserGone) {
		c.JSON(http.StatusUnauthorized, gin.H{"code": "invalid_token"})
		return
	}
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, user)
}

type credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// readCredentials 限制请求体大小，只接受一个 UTF-8 JSON 对象，保留密码原文。
func readCredentials(c *gin.Context) (credentials, error) {
	var input credentials
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	if err != nil || !utf8.Valid(body) || json.Unmarshal(body, &input) != nil {
		return credentials{}, errInvalidInput
	}
	return input, nil
}

// register 解析注册请求，在数据库提交成功后返回公开用户字段。
func (h handler) register(c *gin.Context) {
	input, err := readCredentials(c)
	if err != nil {
		h.fail(c, err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	user, err := h.service.Register(ctx, input.Email, input.Password)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusCreated, user)
}

// login 解析登录请求，成功后返回访问令牌并禁止缓存凭据。
func (h handler) login(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	input, err := readCredentials(c)
	if err != nil {
		h.fail(c, err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	token, err := h.service.Login(ctx, input.Email, input.Password)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, token)
}

// fail 将业务错误映射成稳定响应，日志只记录操作名，避免泄露凭据和驱动错误详情。
func (h handler) fail(c *gin.Context, err error) {
	switch {
	case errors.Is(err, errInvalidInput):
		c.JSON(http.StatusBadRequest, gin.H{"code": "invalid_input", "message": errInvalidInput.Error()})
	case errors.Is(err, errEmailTaken):
		c.JSON(http.StatusConflict, gin.H{"code": "email_taken", "message": errEmailTaken.Error()})
	case errors.Is(err, errInvalidCredentials):
		c.JSON(http.StatusUnauthorized, gin.H{"code": "invalid_credentials", "message": errInvalidCredentials.Error()})
	default:
		h.logger.ErrorContext(c.Request.Context(), "用户请求处理失败", "route", c.FullPath())
		c.JSON(http.StatusInternalServerError, gin.H{"code": "internal_error"})
	}
}
