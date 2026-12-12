package organisationmembers

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/nico-hua/hooklane/internal/auth"
	"github.com/nico-hua/hooklane/internal/common/httpapi"
	"github.com/nico-hua/hooklane/internal/organisations"
)

type handler struct {
	service *Service
	logger  *slog.Logger
}

// RegisterRoutes 在已验证身份的 /v1 分组中注册组织成员的查询和移除接口。
func RegisterRoutes(protected *gin.RouterGroup, service *Service, logger *slog.Logger) {
	h := handler{service: service, logger: logger}
	routes := protected.Group("", httpapi.WithTimeout)
	routes.GET("/organisations/:organisationID/members", h.members)
	routes.DELETE("/organisations/:organisationID/members/:userID", h.removeMember)
}

// members 读取路径指定的组织，通过认证用户的成员资格获取可见名册。
func (h handler) members(c *gin.Context) {
	orgID, ok := httpapi.ParseUUID(c.Param("organisationID"))
	if !ok {
		h.fail(c, organisations.ErrNotFound)
		return
	}
	members, err := h.service.Members(c.Request.Context(), auth.UserID(c), orgID)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, members)
}

// removeMember 解析组织与目标成员的标识，从认证上下文取得操作人。
func (h handler) removeMember(c *gin.Context) {
	orgID, ok := httpapi.ParseUUID(c.Param("organisationID"))
	if !ok {
		h.fail(c, organisations.ErrNotFound)
		return
	}
	targetID, ok := httpapi.ParseUUID(c.Param("userID"))
	if !ok {
		h.fail(c, organisations.ErrNotFound)
		return
	}
	if err := h.service.RemoveMember(c.Request.Context(), auth.UserID(c), orgID, targetID); err != nil {
		h.fail(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// fail 按本模块的业务错误映射返回响应，内部错误仅记录路由。
func (h handler) fail(c *gin.Context, err error) {
	httpapi.WriteError(c, h.logger, "组织请求处理失败", err, businessErrors)
}

var businessErrors = []httpapi.ErrorMapping{
	{Err: organisations.ErrForbidden, Status: http.StatusForbidden, Code: "forbidden"},
	{Err: ErrOwnerProtected, Status: http.StatusConflict, Code: "owner_protected"},
	{Err: organisations.ErrNotFound, Status: http.StatusNotFound, Code: "not_found"},
}
