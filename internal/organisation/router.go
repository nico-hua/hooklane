package organisation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/auth"
)

type handler struct {
	service *Service
	logger  *slog.Logger
}

// RegisterRoutes 在已挂载 RequireAccessToken 的 /v1 分组下注册组织与通知接口。
func RegisterRoutes(protected *gin.RouterGroup, service *Service, logger *slog.Logger) {
	h := handler{service: service, logger: logger}
	routes := protected.Group("", withTimeout)
	routes.POST("/organisations", h.create)
	routes.GET("/organisations", h.list)
	routes.GET("/organisations/:id/members", h.members)
	routes.DELETE("/organisations/:id/members/:userID", h.removeMember)
	routes.POST("/organisations/:id/invites", h.invite)
	routes.GET("/me/organisation-invites", h.pending)
	routes.POST("/me/organisation-invites/:id/accept", h.respond(true))
	routes.POST("/me/organisation-invites/:id/decline", h.respond(false))
}

// withTimeout 为当前请求的数据库操作共用五秒期限，客户端断开也会取消等待。
func withTimeout(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	c.Request = c.Request.WithContext(ctx)
	c.Next()
}

// readInput 只接受一个限长的 UTF-8 JSON 对象，并拒绝客户端额外指定身份或角色。
func readInput(c *gin.Context, dst any) error {
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	if err != nil || !utf8.Valid(body) {
		return ErrInvalidInput
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		return ErrInvalidInput
	}
	return nil
}

// resourceID 解析路径中的 UUID，无效标识与不存在的资源返回相同结果。
func resourceID(raw string) (pgtype.UUID, error) {
	var id pgtype.UUID
	if err := id.Scan(raw); err != nil || !strings.EqualFold(id.String(), raw) {
		return pgtype.UUID{}, ErrNotFound
	}
	return id, nil
}

// create 将组织名称交给服务，创建者身份始终来自认证上下文。
func (h handler) create(c *gin.Context) {
	var input struct {
		Name string `json:"name"`
	}
	if err := readInput(c, &input); err != nil {
		h.fail(c, err)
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

// members 读取路径指定的组织，通过认证用户的成员资格获取可见名册。
func (h handler) members(c *gin.Context) {
	id, err := resourceID(c.Param("id"))
	if err != nil {
		h.fail(c, err)
		return
	}
	members, err := h.service.Members(c.Request.Context(), auth.UserID(c), id)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, members)
}

// removeMember 解析组织与目标成员的标识，从认证上下文取得操作人。
func (h handler) removeMember(c *gin.Context) {
	orgID, err := resourceID(c.Param("id"))
	if err != nil {
		h.fail(c, err)
		return
	}
	targetID, err := resourceID(c.Param("userID"))
	if err != nil {
		h.fail(c, err)
		return
	}
	if err := h.service.RemoveMember(c.Request.Context(), auth.UserID(c), orgID, targetID); err != nil {
		h.fail(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// invite 读取组织和目标邮箱，由服务校验当前用户的邀请权限。
func (h handler) invite(c *gin.Context) {
	id, err := resourceID(c.Param("id"))
	if err != nil {
		h.fail(c, err)
		return
	}
	var input struct {
		Email string `json:"email"`
	}
	if err := readInput(c, &input); err != nil {
		h.fail(c, err)
		return
	}
	invite, err := h.service.Invite(c.Request.Context(), auth.UserID(c), id, input.Email)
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
		id, err := resourceID(c.Param("id"))
		if err == nil {
			err = h.service.Respond(c.Request.Context(), auth.UserID(c), id, accept)
		}
		if err != nil {
			h.fail(c, err)
			return
		}
		c.Status(http.StatusNoContent)
	}
}

// fail 将业务结果映射到稳定的错误码，数据库错误仅记录路由和操作结果。
func (h handler) fail(c *gin.Context, err error) {
	for _, item := range businessErrors {
		if errors.Is(err, item.err) {
			c.JSON(item.status, gin.H{"code": item.code, "message": item.err.Error()})
			return
		}
	}
	h.logger.ErrorContext(c.Request.Context(), "组织请求处理失败", "route", c.FullPath())
	c.JSON(http.StatusInternalServerError, gin.H{"code": "internal_error"})
}

var businessErrors = []struct {
	err    error
	status int
	code   string
}{
	{ErrInvalidInput, http.StatusBadRequest, "invalid_input"},
	{ErrOwnerExists, http.StatusConflict, "owner_exists"},
	{ErrForbidden, http.StatusForbidden, "forbidden"},
	{ErrOwnerProtected, http.StatusConflict, "owner_protected"},
	{ErrNotFound, http.StatusNotFound, "not_found"},
	{ErrEmailNotFound, http.StatusNotFound, "email_not_found"},
	{ErrSelfInvite, http.StatusBadRequest, "self_invite"},
	{ErrAlreadyMember, http.StatusConflict, "already_member"},
	{ErrInvitePending, http.StatusConflict, "invite_pending"},
	{ErrInviteHandled, http.StatusConflict, "invite_handled"},
	{ErrInviteExpired, http.StatusGone, "invite_expired"},
}
