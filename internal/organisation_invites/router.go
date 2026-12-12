package organisationinvites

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

// RegisterRoutes 在已验证身份的 /v1 分组中注册组织邀请的发送和收件人操作接口。
func RegisterRoutes(protected *gin.RouterGroup, service *Service, logger *slog.Logger) {
	h := handler{service: service, logger: logger}
	routes := protected.Group("", httpapi.WithTimeout)
	routes.POST("/organisations/:organisationID/invites", h.invite)
	routes.GET("/me/organisation-invites", h.pending)
	routes.POST("/me/organisation-invites/:inviteID/accept", h.respond(true))
	routes.POST("/me/organisation-invites/:inviteID/decline", h.respond(false))
}

// invite 读取组织和目标邮箱，由服务校验当前用户的邀请权限。
func (h handler) invite(c *gin.Context) {
	orgID, ok := httpapi.ParseUUID(c.Param("organisationID"))
	if !ok {
		h.fail(c, organisations.ErrNotFound)
		return
	}
	var input struct {
		Email string `json:"email"`
	}
	if !httpapi.ReadInput(c, &input) {
		h.fail(c, organisations.ErrInvalidInput)
		return
	}
	invite, err := h.service.Invite(c.Request.Context(), auth.UserID(c), orgID, input.Email)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusCreated, invite)
}

// pending 仅返回当前受邀用户仍可处理的站内邀请。
func (h handler) pending(c *gin.Context) {
	invites, err := h.service.Pending(c.Request.Context(), auth.UserID(c))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, invites)
}

// respond 绑定路由指定的接受或拒绝操作，成功时返回空响应。
func (h handler) respond(accept bool) gin.HandlerFunc {
	// 每次请求仅能处理属于当前受邀用户的记录。
	return func(c *gin.Context) {
		inviteID, ok := httpapi.ParseUUID(c.Param("inviteID"))
		if !ok {
			h.fail(c, organisations.ErrNotFound)
			return
		}
		if err := h.service.Respond(c.Request.Context(), auth.UserID(c), inviteID, accept); err != nil {
			h.fail(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	}
}

// fail 按本模块的业务错误映射返回响应，内部错误仅记录路由。
func (h handler) fail(c *gin.Context, err error) {
	httpapi.WriteError(c, h.logger, "组织请求处理失败", err, businessErrors)
}

var businessErrors = []httpapi.ErrorMapping{
	{Err: organisations.ErrInvalidInput, Status: http.StatusBadRequest, Code: "invalid_input"},
	{Err: organisations.ErrForbidden, Status: http.StatusForbidden, Code: "forbidden"},
	{Err: organisations.ErrNotFound, Status: http.StatusNotFound, Code: "not_found"},
	{Err: ErrEmailNotFound, Status: http.StatusNotFound, Code: "email_not_found"},
	{Err: ErrSelfInvite, Status: http.StatusBadRequest, Code: "self_invite"},
	{Err: ErrAlreadyMember, Status: http.StatusConflict, Code: "already_member"},
	{Err: ErrInvitePending, Status: http.StatusConflict, Code: "invite_pending"},
	{Err: ErrInviteHandled, Status: http.StatusConflict, Code: "invite_handled"},
	{Err: ErrInviteExpired, Status: http.StatusGone, Code: "invite_expired"},
}
