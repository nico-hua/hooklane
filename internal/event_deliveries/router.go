package eventdeliveries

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

// RegisterRoutes 在 JWT 鉴权分组下注册事件的投递列表和项目内投递详情。
func RegisterRoutes(protected *gin.RouterGroup, service *Service, logger *slog.Logger) {
	h := handler{service: service, logger: logger}
	group := protected.Group("/organisations/:organisationID/projects/:projectID", httpapi.WithTimeout)
	group.GET("/events/:eventID/deliveries", h.list)
	group.GET("/deliveries/:deliveryID", h.get)
}

var deliveryErrors = []httpapi.ErrorMapping{
	{Err: errInput, Status: http.StatusBadRequest, Code: "invalid_input"},
	{Err: errNotFound, Status: http.StatusNotFound, Code: "not_found"},
}

// fail 映射投递查询错误，内部错误仅记录路由。
func (h handler) fail(c *gin.Context, err error) {
	httpapi.WriteError(c, h.logger, "投递记录查询失败", err, deliveryErrors)
}

// requestScope 从已验证的用户身份和路径中的组织、项目标识构造查询范围。
func (h handler) requestScope(c *gin.Context) (scope, bool) {
	org, orgOK := httpapi.ParseUUID(c.Param("organisationID"))
	project, projectOK := httpapi.ParseUUID(c.Param("projectID"))
	if !orgOK || !projectOK {
		h.fail(c, errInput)
		return scope{}, false
	}
	return scope{userID: auth.UserID(c), orgID: org, projectID: project}, true
}

// list 校验事件标识和分页参数，返回成员可见的投递数组。
func (h handler) list(c *gin.Context) {
	eventID, valid := httpapi.ParseUUID(c.Param("eventID"))
	limit, offset, err := httpapi.ParsePage(c.Request.URL.RawQuery)
	if !valid || err != nil {
		h.fail(c, errInput)
		return
	}
	sc, ok := h.requestScope(c)
	if !ok {
		return
	}
	items, total, err := h.service.list(c.Request.Context(), sc, eventID, limit, offset)
	if err != nil {
		h.fail(c, err)
		return
	}
	httpapi.WritePage(c, items, total)
}

// get 校验投递标识，归属不匹配与投递不存在统一返回 404。
func (h handler) get(c *gin.Context) {
	deliveryID, valid := httpapi.ParseUUID(c.Param("deliveryID"))
	if !valid {
		h.fail(c, errInput)
		return
	}
	sc, ok := h.requestScope(c)
	if !ok {
		return
	}
	item, err := h.service.get(c.Request.Context(), sc, deliveryID)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}
