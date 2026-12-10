package project

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/auth"
	"github.com/nico-hua/hooklane/internal/httpapi"
)

type handler struct {
	service *Service
	logger  *slog.Logger
}

// RegisterRoutes 在已有 JWT 鉴权的 /v1 分组中挂载组织下的项目接口。
func RegisterRoutes(protected *gin.RouterGroup, service *Service, logger *slog.Logger) {
	h := handler{service: service, logger: logger}
	routes := protected.Group("/organisations/:id/projects", httpapi.WithTimeout)
	routes.POST("", h.saveProject)
	routes.GET("", h.projects)
	routes.GET("/:projectID", h.getProject)
	routes.PATCH("/:projectID", h.saveProject)
}

// fail 将项目业务错误映射为公开响应，内部错误仅记录路由。
func (h handler) fail(c *gin.Context, err error) {
	for _, item := range projectErrors {
		if errors.Is(err, item.err) {
			c.JSON(item.status, gin.H{"code": item.code, "message": item.err.Error()})
			return
		}
	}
	h.logger.ErrorContext(c.Request.Context(), "项目请求处理失败", "route", c.FullPath())
	c.JSON(http.StatusInternalServerError, gin.H{"code": "internal_error"})
}

var projectErrors = []struct {
	err    error
	status int
	code   string
}{
	{errProjectInput, http.StatusBadRequest, "invalid_input"},
	{errProjectForbidden, http.StatusForbidden, "forbidden"},
	{errNotFound, http.StatusNotFound, "not_found"},
	{errProjectNameTaken, http.StatusConflict, "project_name_taken"},
}

// saveProject 解析新建或改名请求。组织和项目标识取自路由，身份来自认证上下文。
func (h handler) saveProject(c *gin.Context) {
	orgID, ok := httpapi.ParseUUID(c.Param("id"))
	if !ok {
		h.fail(c, errProjectInput)
		return
	}
	status := http.StatusCreated
	var projectID *pgtype.UUID
	if c.Request.Method == http.MethodPatch {
		id, ok := httpapi.ParseUUID(c.Param("projectID"))
		if !ok {
			h.fail(c, errProjectInput)
			return
		}
		projectID = &id
		status = http.StatusOK
	}
	var input struct {
		Name string `json:"name"`
	}
	if !httpapi.ReadInput(c, &input) {
		h.fail(c, errProjectInput)
		return
	}
	project, err := h.service.SaveProject(c.Request.Context(), auth.UserID(c), orgID, projectID, input.Name)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(status, project)
}

// pageNumber 读取单个非负十进制分页参数，仅当参数缺失时使用默认值。
func pageNumber(query url.Values, key string, fallback int64) (int64, error) {
	values, exists := query[key]
	if !exists {
		return fallback, nil
	}
	if len(values) != 1 {
		return 0, errProjectInput
	}
	n, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil || n < 0 {
		return 0, errProjectInput
	}
	return n, nil
}

// projects 校验组织标识及分页参数，返回当前成员可见的项目数组。
func (h handler) projects(c *gin.Context) {
	orgID, ok := httpapi.ParseUUID(c.Param("id"))
	if !ok {
		h.fail(c, errProjectInput)
		return
	}
	query, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		h.fail(c, errProjectInput)
		return
	}
	limit, err := pageNumber(query, "limit", 50)
	if err != nil || limit < 1 || limit > 100 {
		h.fail(c, errProjectInput)
		return
	}
	offset, err := pageNumber(query, "offset", 0)
	if err != nil {
		h.fail(c, errProjectInput)
		return
	}
	items, err := h.service.Projects(c.Request.Context(), auth.UserID(c), orgID, int32(limit), offset)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, items)
}

// getProject 校验两个路径标识，由服务按当前用户的组织成员资格查询详情。
func (h handler) getProject(c *gin.Context) {
	orgID, ok := httpapi.ParseUUID(c.Param("id"))
	if !ok {
		h.fail(c, errProjectInput)
		return
	}
	projectID, ok := httpapi.ParseUUID(c.Param("projectID"))
	if !ok {
		h.fail(c, errProjectInput)
		return
	}
	project, err := h.service.GetProject(c.Request.Context(), auth.UserID(c), orgID, projectID)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, project)
}
