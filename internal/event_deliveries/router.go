package eventdeliveries

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/auth"
	"github.com/nico-hua/hooklane/internal/common/eventtype"
	"github.com/nico-hua/hooklane/internal/common/httpapi"
)

type handler struct {
	service *Service
	logger  *slog.Logger
}

// RegisterRoutes 在 JWT 分组内注册投递管理、执行历史和死信重放接口。
func RegisterRoutes(protected *gin.RouterGroup, service *Service, logger *slog.Logger) {
	h := handler{service: service, logger: logger}
	group := protected.Group("/organisations/:organisationID/projects/:projectID", httpapi.WithTimeout)
	group.GET("/events/:eventID/deliveries", h.list)
	group.GET("/deliveries", h.listProject)
	group.GET("/deliveries/:deliveryID", h.get)
	group.GET("/deliveries/:deliveryID/attempts", h.attempts)
	group.POST("/deliveries/:deliveryID/replay", h.replay)
}

var deliveryErrors = []httpapi.ErrorMapping{
	{Err: errInput, Status: http.StatusBadRequest, Code: "invalid_input"},
	{Err: errNotFound, Status: http.StatusNotFound, Code: "not_found"},
	{Err: errForbidden, Status: http.StatusForbidden, Code: "forbidden"},
	{Err: errReplayConflict, Status: http.StatusConflict, Code: "replay_conflict"},
}

// fail 映射投递查询错误，内部错误仅记录路由。
func (h handler) fail(c *gin.Context, err error) {
	httpapi.WriteError(c, h.logger, "投递请求处理失败", err, deliveryErrors)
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

// deliveryScope 统一校验项目和投递路径，用户身份始终取自 JWT。
func (h handler) deliveryScope(c *gin.Context) (scope, pgtype.UUID, bool) {
	sc, ok := h.requestScope(c)
	if !ok {
		return scope{}, pgtype.UUID{}, false
	}
	id, valid := httpapi.ParseUUID(c.Param("deliveryID"))
	if !valid {
		h.fail(c, errInput)
	}
	return sc, id, valid
}

// get 校验投递标识，归属不匹配与投递不存在统一返回 404。
func (h handler) get(c *gin.Context) {
	sc, id, ok := h.deliveryScope(c)
	if !ok {
		return
	}
	item, err := visibleDelivery(c.Request.Context(), h.service.pool, sc, id)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

// parseFilters 拒绝重复参数及无效值，省略的筛选条件传给数据库时为 NULL。
func parseFilters(c *gin.Context) (filters, bool) {
	var f filters
	if values, present := c.GetQueryArray("status"); present {
		if len(values) != 1 {
			return f, false
		}
		switch values[0] {
		case "pending", "processing", "succeeded", "dead_letter", "retry_scheduled":
			f.status = pgtype.Text{String: values[0], Valid: true}
		default:
			return f, false
		}
	}
	if values, present := c.GetQueryArray("endpoint_id"); present {
		id, valid := httpapi.ParseUUID(values[0])
		if len(values) != 1 || !valid {
			return f, false
		}
		f.endpointID = id
	}
	if values, present := c.GetQueryArray("event_type"); present {
		value, valid := eventtype.Normalize(values[0])
		if len(values) != 1 || !valid {
			return f, false
		}
		f.eventType = pgtype.Text{String: value, Valid: true}
	}
	return f, true
}

// listProject 返回指定项目下符合组合筛选条件的投递分页。
func (h handler) listProject(c *gin.Context) {
	sc, ok := h.requestScope(c)
	if !ok {
		return
	}
	limit, offset, err := httpapi.ParsePage(c.Request.URL.RawQuery)
	f, valid := parseFilters(c)
	if err != nil || !valid {
		h.fail(c, errInput)
		return
	}
	items, total, err := h.service.listProject(c.Request.Context(), sc, f, limit, offset)
	if err != nil {
		h.fail(c, err)
		return
	}
	httpapi.WritePage(c, items, total)
}

// attempts 按尝试序号倒序返回成员可见的历史执行记录。
func (h handler) attempts(c *gin.Context) {
	sc, id, ok := h.deliveryScope(c)
	if !ok {
		return
	}
	limit, offset, err := httpapi.ParsePage(c.Request.URL.RawQuery)
	if err != nil {
		h.fail(c, errInput)
		return
	}
	items, total, err := h.service.attempts(c.Request.Context(), sc, id, limit, offset)
	if err != nil {
		h.fail(c, err)
		return
	}
	httpapi.WritePage(c, items, total)
}

// replay 只接收用户看到的正整数代次，202 表示新调度已持久化。
func (h handler) replay(c *gin.Context) {
	sc, id, ok := h.deliveryScope(c)
	if !ok {
		return
	}
	var input struct {
		Generation int32 `json:"generation"`
	}
	if !httpapi.ReadInput(c, &input) || input.Generation < 1 {
		h.fail(c, errInput)
		return
	}
	result, err := h.service.replay(c.Request.Context(), sc, id, input.Generation)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusAccepted, result)
}
