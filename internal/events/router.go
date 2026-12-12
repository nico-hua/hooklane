package events

import (
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/auth"
	"github.com/nico-hua/hooklane/internal/common/httpapi"
)

type handler struct {
	service *Service
	logger  *slog.Logger
}

// RegisterRoutes 在 JWT 鉴权分组中注册事件创建、列表和详情。
func RegisterRoutes(protected *gin.RouterGroup, service *Service, logger *slog.Logger) {
	h := handler{service: service, logger: logger}
	group := protected.Group("/organisations/:id/projects/:projectID/events", httpapi.WithTimeout)
	group.POST("", h.create)
	group.GET("", h.list)
	group.GET("/:eventID", h.get)
}

var errTooLarge = errors.New("请求体超过 1 MiB")

var eventErrors = []httpapi.ErrorMapping{
	{Err: errInput, Status: http.StatusBadRequest, Code: "invalid_input"},
	{Err: errForbidden, Status: http.StatusForbidden, Code: "forbidden"},
	{Err: errNotFound, Status: http.StatusNotFound, Code: "not_found"},
	{Err: errConflict, Status: http.StatusConflict, Code: "idempotency_conflict"},
	{Err: errTooLarge, Status: http.StatusRequestEntityTooLarge, Code: "payload_too_large"},
}

// fail 映射公开错误，日志不记录幂等键、事件内容或数据库错误原文。
func (h handler) fail(c *gin.Context, err error) {
	httpapi.WriteError(c, h.logger, "事件请求处理失败", err, eventErrors)
}

// requestScope 将路径中的组织与项目标识和经过认证的用户组合为访问范围。
func (h handler) requestScope(c *gin.Context) (scope, bool) {
	org, orgOK := httpapi.ParseUUID(c.Param("id"))
	project, projectOK := httpapi.ParseUUID(c.Param("projectID"))
	if !orgOK || !projectOK {
		h.fail(c, errInput)
		return scope{}, false
	}
	return scope{userID: auth.UserID(c), orgID: org, projectID: project}, true
}

// create 校验写权限和请求大小，事务提交后用状态码区分新建与幂等重放。
func (h handler) create(c *gin.Context) {
	sc, ok := h.requestScope(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if err := checkOwner(ctx, h.service.pool, sc); err != nil {
		h.fail(c, err)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			h.fail(c, errTooLarge)
		} else {
			h.fail(c, errInput)
		}
		return
	}
	keys := c.Request.Header.Values("Idempotency-Key")
	// 拒绝重复键和非法 Unicode，避免不同请求被静默替换为同一份内容。
	var body createInput
	if len(keys) != 1 || json.Unmarshal(raw, &body, json.RejectUnknownMembers(true)) != nil {
		h.fail(c, errInput)
		return
	}
	item, created, err := h.service.create(ctx, sc, keys[0], body)
	if err != nil {
		h.fail(c, err)
		return
	}
	if created {
		c.JSON(http.StatusAccepted, item)
		return
	}
	c.JSON(http.StatusOK, item)
}

// list 接收分页参数和可选的单个事件类型，省略筛选条件时返回所有类型。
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
	var filter pgtype.Text
	if values, present := c.GetQueryArray("event_type"); present {
		value, err := normalizeType(values[0])
		if err != nil || len(values) != 1 {
			h.fail(c, errInput)
			return
		}
		filter = pgtype.Text{String: value, Valid: true}
	}
	items, total, err := h.service.list(c.Request.Context(), sc, filter, limit, offset)
	if err != nil {
		h.fail(c, err)
		return
	}
	httpapi.WritePage(c, items, total)
}

// get 查询当前成员在指定组织和项目下可见的事件详情。
func (h handler) get(c *gin.Context) {
	sc, ok := h.requestScope(c)
	if !ok {
		return
	}
	id, ok := httpapi.ParseUUID(c.Param("eventID"))
	if !ok {
		h.fail(c, errInput)
		return
	}
	item, err := h.service.get(c.Request.Context(), sc, id)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}
