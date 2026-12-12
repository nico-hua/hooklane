package subscriptions

import (
	"encoding/json"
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

// RegisterRoutes 在 JWT 鉴权分组下注册端点唯一订阅的读写接口。
func RegisterRoutes(protected *gin.RouterGroup, service *Service, logger *slog.Logger) {
	h := handler{service: service, logger: logger}
	group := protected.Group("/organisations/:organisationID/projects/:projectID/endpoints/:endpointID/subscription", httpapi.WithTimeout)
	group.GET("", h.get)
	group.POST("", h.save)
	group.PATCH("", h.save)
}

var subscriptionErrors = []httpapi.ErrorMapping{
	{Err: errInput, Status: http.StatusBadRequest, Code: "invalid_input"},
	{Err: errNotFound, Status: http.StatusNotFound, Code: "not_found"},
	{Err: errForbidden, Status: http.StatusForbidden, Code: "forbidden"},
	{Err: errExists, Status: http.StatusConflict, Code: "subscription_exists"},
}

// fail 映射订阅错误，日志仅记录失败路由。
func (h handler) fail(c *gin.Context, err error) {
	httpapi.WriteError(c, h.logger, "订阅请求处理失败", err, subscriptionErrors)
}

// requestScope 解析路径中的三个必填标识，用户身份取自已校验的令牌。
func (h handler) requestScope(c *gin.Context) (scope, bool) {
	org, orgOK := httpapi.ParseUUID(c.Param("organisationID"))
	project, projectOK := httpapi.ParseUUID(c.Param("projectID"))
	endpoint, endpointOK := httpapi.ParseUUID(c.Param("endpointID"))
	if !orgOK || !projectOK || !endpointOK {
		h.fail(c, errInput)
		return scope{}, false
	}
	return scope{userID: auth.UserID(c), orgID: org, projectID: project, endpointID: endpoint}, true
}

// parseChanges 按字段是否出现区分省略与显式空值，创建时由数据库设置初始状态。
func parseChanges(body map[string]json.RawMessage, create bool) (changes, error) {
	var input changes
	if len(body) == 0 {
		return changes{}, errInput
	}
	for key, raw := range body {
		switch key {
		case "event_types":
			var values []string
			// JSON null 数组元素解码为字符串零值，由事件类型校验统一拒绝。
			if err := json.Unmarshal(raw, &values); err != nil {
				return changes{}, errInput
			}
			normalized, err := normalizeEventTypes(values)
			if err != nil {
				return changes{}, err
			}
			input.eventTypes = normalized
		case "status":
			if create || json.Unmarshal(raw, &input.status) != nil || (input.status != "active" && input.status != "disabled") {
				return changes{}, errInput
			}
		default:
			return changes{}, errInput
		}
	}
	return input, nil
}

// get 返回订阅对象或表示尚未配置的 JSON null。
func (h handler) get(c *gin.Context) {
	sc, ok := h.requestScope(c)
	if !ok {
		return
	}
	item, err := h.service.get(c.Request.Context(), sc)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

// save 校验请求体，将创建或部分更新交给订阅服务。
func (h handler) save(c *gin.Context) {
	sc, ok := h.requestScope(c)
	if !ok {
		return
	}
	var body map[string]json.RawMessage
	if !httpapi.ReadLimitedInput(c, &body, 32<<10) {
		h.fail(c, errInput)
		return
	}
	create := c.Request.Method == http.MethodPost
	input, err := parseChanges(body, create)
	if err != nil {
		h.fail(c, err)
		return
	}
	item, err := h.service.save(c.Request.Context(), sc, input, create)
	if err != nil {
		h.fail(c, err)
		return
	}
	status := http.StatusOK
	if create {
		status = http.StatusCreated
	}
	c.JSON(status, item)
}
