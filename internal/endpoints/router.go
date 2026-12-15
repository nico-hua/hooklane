package endpoints

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/nico-hua/hooklane/internal/auth"
	"github.com/nico-hua/hooklane/internal/common/httpapi"
	"github.com/nico-hua/hooklane/internal/endpoint_secrets"
)

type handler struct {
	service *Service
	logger  *slog.Logger
}

// RegisterRoutes 在 JWT 鉴权分组下注册端点管理和签名密钥首次初始化接口。
func RegisterRoutes(protected *gin.RouterGroup, service *Service, logger *slog.Logger) {
	h := handler{service: service, logger: logger}
	group := protected.Group("/organisations/:organisationID/projects/:projectID/endpoints", httpapi.WithTimeout)
	group.POST("", h.save)
	group.GET("", h.list)
	group.GET("/:endpointID", h.get)
	group.GET("/:endpointID/circuit-breaker", h.breakerStatus)
	group.PATCH("/:endpointID", h.save)
	group.POST("/:endpointID/secret", h.initializeSecret)
}

var endpointErrors = []httpapi.ErrorMapping{
	{Err: errBreakerUnavailable, Status: http.StatusServiceUnavailable, Code: "circuit_breaker_unavailable"},
	{Err: endpointsecrets.ErrExists, Status: http.StatusConflict, Code: "endpoint_secret_exists"},
	{Err: errInput, Status: http.StatusBadRequest, Code: "invalid_input"},
	{Err: errNotFound, Status: http.StatusNotFound, Code: "not_found"},
	{Err: errForbidden, Status: http.StatusForbidden, Code: "forbidden"},
	{Err: errNameTaken, Status: http.StatusConflict, Code: "endpoint_name_taken"},
}

// fail 将业务错误映射到公开响应，内部错误只记录路由。
func (h handler) fail(c *gin.Context, err error) {
	httpapi.WriteError(c, h.logger, "端点请求处理失败", err, endpointErrors)
}

// requestScope 从已验证的用户身份及路径构造资源范围，无效 UUID 由当前处理函数直接返回输入错误。
func (h handler) requestScope(c *gin.Context) (scope, bool) {
	var sc scope
	var ok bool
	if sc.orgID, ok = httpapi.ParseUUID(c.Param("organisationID")); !ok {
		h.fail(c, errInput)
		return scope{}, false
	}
	if sc.projectID, ok = httpapi.ParseUUID(c.Param("projectID")); !ok {
		h.fail(c, errInput)
		return scope{}, false
	}
	if raw := c.Param("endpointID"); raw != "" {
		if sc.endpointID, ok = httpapi.ParseUUID(raw); !ok {
			h.fail(c, errInput)
			return scope{}, false
		}
	}
	sc.userID = auth.UserID(c)
	return sc, true
}

// save 按请求方法校验可写字段，将创建或局部更新交给服务。
func (h handler) save(c *gin.Context) {
	sc, ok := h.requestScope(c)
	if !ok {
		return
	}
	var input map[string]json.RawMessage
	// 32 KiB 足以容纳最大合法字段组合，包括以 UTF-16 代理对转义的 Unicode 文本。
	if !httpapi.ReadLimitedInput(c, &input, 32<<10) {
		h.fail(c, errInput)
		return
	}
	create := c.Request.Method == http.MethodPost
	changes, err := parseFields(input, create)
	if err != nil {
		h.fail(c, err)
		return
	}
	if create {
		item, err := h.service.create(c.Request.Context(), sc, changes)
		if err != nil {
			h.fail(c, err)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusCreated, item)
		return
	}
	item, err := h.service.update(c.Request.Context(), sc, changes)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

// initializeSecret 只允许首次生成服务端密钥，不接收客户端指定的密钥或参数。
func (h handler) initializeSecret(c *gin.Context) {
	sc, ok := h.requestScope(c)
	if !ok {
		return
	}
	if c.Request.ContentLength != 0 {
		var input map[string]any
		if !httpapi.ReadInput(c, &input) || input == nil || len(input) != 0 {
			h.fail(c, errInput)
			return
		}
	}
	secret, err := h.service.initializeSecret(c.Request.Context(), sc)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusCreated, gin.H{"id": sc.endpointID.String(), "signing_enabled": true, "secret": secret})
}

// list 解析分页并返回当前用户在指定项目中可见的端点数组。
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

// breakerStatus 按当前成员可见范围返回实时熔断状态，禁止浏览器缓存冷却时间。
func (h handler) breakerStatus(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	sc, ok := h.requestScope(c)
	if !ok {
		return
	}
	item, err := h.service.status(c.Request.Context(), sc)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

// get 读取路径内指定的端点，归属不匹配与不存在的资源统一返回 404。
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
