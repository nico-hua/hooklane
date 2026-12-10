package organisations

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/nico-hua/hooklane/internal/auth"
	"github.com/nico-hua/hooklane/internal/common/httpapi"
)

type handler struct {
	service *Service
	logger  *slog.Logger
}

// RegisterRoutes 在已验证身份的 /v1 分组中注册组织的创建和列表接口。
func RegisterRoutes(protected *gin.RouterGroup, service *Service, logger *slog.Logger) {
	h := handler{service: service, logger: logger}
	routes := protected.Group("", httpapi.WithTimeout)
	routes.POST("/organisations", h.create)
	routes.GET("/organisations", h.list)
}

// create 将组织名称交给服务，创建者身份始终来自认证上下文。
func (h handler) create(c *gin.Context) {
	var input struct {
		Name string `json:"name"`
	}
	if !httpapi.ReadInput(c, &input) {
		h.fail(c, ErrInvalidInput)
		return
	}
	org, err := h.service.Create(c.Request.Context(), auth.UserID(c), input.Name)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusCreated, org)
}

// list 返回当前用户所属的组织及其在各组织内的角色。
func (h handler) list(c *gin.Context) {
	orgs, err := h.service.List(c.Request.Context(), auth.UserID(c))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, orgs)
}

// fail 按本模块的业务错误映射返回响应，内部错误仅记录路由。
func (h handler) fail(c *gin.Context, err error) {
	httpapi.WriteError(c, h.logger, "组织请求处理失败", err, businessErrors)
}

var businessErrors = []httpapi.ErrorMapping{
	{Err: ErrInvalidInput, Status: http.StatusBadRequest, Code: "invalid_input"},
	{Err: ErrOwnerExists, Status: http.StatusConflict, Code: "owner_exists"},
}
