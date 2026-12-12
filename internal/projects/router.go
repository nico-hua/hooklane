package projects

import (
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

// RegisterRoutes 在已有 JWT 鉴权的 /v1 分组中挂载组织下的项目接口。
func RegisterRoutes(protected *gin.RouterGroup, service *Service, logger *slog.Logger) {
	h := handler{service: service, logger: logger}
	routes := protected.Group("/organisations/:organisationID/projects", httpapi.WithTimeout)
	routes.POST("", h.saveProject)
	routes.GET("", h.projects)
	routes.GET("/:projectID", h.getProject)
	routes.PATCH("/:projectID", h.saveProject)
}

// fail 将项目业务错误映射为公开响应，内部错误仅记录路由。
func (h handler) fail(c *gin.Context, err error) {
	httpapi.WriteError(c, h.logger, "项目请求处理失败", err, projectErrors)
}

var projectErrors = []httpapi.ErrorMapping{
	{Err: errProjectInput, Status: http.StatusBadRequest, Code: "invalid_input"},
	{Err: errProjectForbidden, Status: http.StatusForbidden, Code: "forbidden"},
	{Err: errNotFound, Status: http.StatusNotFound, Code: "not_found"},
	{Err: errProjectNameTaken, Status: http.StatusConflict, Code: "project_name_taken"},
}

// saveProject 解析新建或改名请求。组织和项目标识取自路由，身份来自认证上下文。
func (h handler) saveProject(c *gin.Context) {
	orgID, ok := httpapi.ParseUUID(c.Param("organisationID"))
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

// projects 校验组织标识及分页参数，返回当前成员可见的项目数组。
func (h handler) projects(c *gin.Context) {
	orgID, ok := httpapi.ParseUUID(c.Param("organisationID"))
	if !ok {
		h.fail(c, errProjectInput)
		return
	}
	limit, offset, err := httpapi.ParsePage(c.Request.URL.RawQuery)
	if err != nil {
		h.fail(c, errProjectInput)
		return
	}
	items, total, err := h.service.Projects(c.Request.Context(), auth.UserID(c), orgID, limit, offset)
	if err != nil {
		h.fail(c, err)
		return
	}
	httpapi.WritePage(c, items, total)
}

// getProject 校验两个路径标识，由服务按当前用户的组织成员资格查询详情。
func (h handler) getProject(c *gin.Context) {
	orgID, ok := httpapi.ParseUUID(c.Param("organisationID"))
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
