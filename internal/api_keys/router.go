package apikeys

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nico-hua/hooklane/internal/auth"
	"github.com/nico-hua/hooklane/internal/common/httpapi"
)

type handler struct {
	service *Service
	logger  *slog.Logger
}

// RegisterRoutes 将密钥管理接口挂载到 JWT 保护的项目路径。
func RegisterRoutes(protected *gin.RouterGroup, service *Service, logger *slog.Logger) {
	h := handler{service: service, logger: logger}
	group := protected.Group("/organisations/:organisationID/projects/:projectID/api-keys", httpapi.WithTimeout)
	group.POST("", h.create)
	group.GET("", h.list)
	group.POST("/:keyID/revoke", h.revoke)
}

var keyErrors = []httpapi.ErrorMapping{
	{Err: errInput, Status: http.StatusBadRequest, Code: "invalid_input"},
	{Err: errNotFound, Status: http.StatusNotFound, Code: "not_found"},
	{Err: errForbidden, Status: http.StatusForbidden, Code: "forbidden"},
	{Err: ErrInvalidKey, Status: http.StatusUnauthorized, Code: "invalid_api_key"},
}

// fail 只公开约定的错误信息，不记录数据库错误或请求头。
func (h handler) fail(c *gin.Context, err error) {
	httpapi.WriteError(c, h.logger, "项目密钥管理失败", err, keyErrors)
}

// requestScope 从 JWT 读取操作者身份，解析组织和项目路径参数。
func (h handler) requestScope(c *gin.Context) (scope, bool) {
	org, orgOK := httpapi.ParseUUID(c.Param("organisationID"))
	project, projectOK := httpapi.ParseUUID(c.Param("projectID"))
	if !orgOK || !projectOK {
		h.fail(c, errInput)
		return scope{}, false
	}
	return scope{userID: auth.UserID(c), orgID: org, projectID: project}, true
}

// create 仅接受名称和可选到期时间，禁止缓存带明文密钥的创建响应。
func (h handler) create(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	sc, ok := h.requestScope(c)
	if !ok {
		return
	}
	var input struct {
		Name      string     `json:"name"`
		ExpiresAt *time.Time `json:"expires_at"`
	}
	if !httpapi.ReadInput(c, &input) {
		h.fail(c, errInput)
		return
	}
	key, err := h.service.create(c.Request.Context(), sc, input.Name, input.ExpiresAt)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusCreated, key)
}

// list 按创建时间倒序返回密钥元数据和总条数。
func (h handler) list(c *gin.Context) {
	sc, ok := h.requestScope(c)
	if !ok {
		return
	}
	limit, offset, err := httpapi.ParsePage(c.Request.URL.RawQuery)
	if err != nil {
		h.fail(c, errInput)
		return
	}
	items, total, err := h.service.list(c.Request.Context(), sc, limit, offset)
	if err != nil {
		h.fail(c, err)
		return
	}
	httpapi.WritePage(c, items, total)
}

// revoke 解析路径中的密钥 ID，首次和重复撤销都返回 204。
func (h handler) revoke(c *gin.Context) {
	sc, ok := h.requestScope(c)
	if !ok {
		return
	}
	id, ok := httpapi.ParseUUID(c.Param("keyID"))
	if !ok {
		h.fail(c, errInput)
		return
	}
	if err := h.service.revoke(c.Request.Context(), sc, id); err != nil {
		h.fail(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
