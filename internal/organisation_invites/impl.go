// Package organisationinvites 管理组织邀请的发送、查询和响应。
package organisationinvites

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	inviterepo "github.com/nico-hua/hooklane/internal/organisation_invites/repo"
	memberrepo "github.com/nico-hua/hooklane/internal/organisation_members/repo"
	"github.com/nico-hua/hooklane/internal/organisations"
	"github.com/nico-hua/hooklane/internal/users"
)

var (
	// ErrEmailNotFound 表示受邀邮箱尚未注册。
	ErrEmailNotFound = errors.New("受邀邮箱尚未注册")
	// ErrSelfInvite 表示邀请发起人与接收人相同。
	ErrSelfInvite = errors.New("不能邀请自己")
	// ErrAlreadyMember 表示受邀用户已加入该组织。
	ErrAlreadyMember = errors.New("该用户已是组织成员")
	// ErrInvitePending 表示同一组织与接收人已有有效邀请。
	ErrInvitePending = errors.New("已有待处理的邀请")
	// ErrInviteHandled 表示邀请已接受或拒绝。
	ErrInviteHandled = errors.New("邀请已处理")
	// ErrInviteExpired 表示邀请已到期。
	ErrInviteExpired = errors.New("邀请已过期")
)

// Service 以调用方提供的共享连接池执行邀请用例，连接池由调用方关闭。
type Service struct {
	pool *pgxpool.Pool
}

// NewService 创建邀请服务，连接按请求从池中获取。
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// InvitationCreated 包含新邀请的标识。
type InvitationCreated struct {
	ID string `json:"id"`
}

// Invite 校验所有者身份，并在同一事务中清理该接收人的过期邀请和写入新邀请。
func (s *Service) Invite(ctx context.Context, userID, orgID pgtype.UUID, email string) (InvitationCreated, error) {
	var inviteID pgtype.UUID
	// 组织行锁串行化所有者的邀请请求，并允许其他事务并发检查成员外键。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := organisations.LockOwnedOrganisation(ctx, tx, userID, orgID); err != nil {
			return err
		}
		normalizedEmail, err := users.NormalizeEmail(email)
		if err != nil {
			return organisations.ErrInvalidInput
		}
		target, err := users.NewService(tx).GetInviteeByEmail(ctx, normalizedEmail)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrEmailNotFound
		}
		if err != nil {
			return err
		}
		if target == userID {
			return ErrSelfInvite
		}
		if err := checkInviteTarget(ctx, tx, orgID, target); err != nil {
			return err
		}
		inviteID, err = inviterepo.New(tx).CreateOrganisationInvite(ctx, inviterepo.CreateOrganisationInviteParams{
			OrganisationID: orgID, InviterID: userID, InviteeID: target,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvitePending
		}
		return err
	})
	if err != nil {
		return InvitationCreated{}, err
	}
	return InvitationCreated{ID: inviteID.String()}, nil
}

// checkInviteTarget 先与旧邀请的处理事务同步，再检查到期时间和最新成员资格。
func checkInviteTarget(ctx context.Context, tx pgx.Tx, orgID, target pgtype.UUID) error {
	q := inviterepo.New(tx)
	pending, err := q.LockPendingInvite(ctx, inviterepo.LockPendingInviteParams{OrganisationID: orgID, InviteeID: target})
	switch {
	case err == nil:
		count, err := q.ExpirePendingInvite(ctx, pending)
		if err != nil {
			return err
		}
		if count == 0 {
			return ErrInvitePending
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	member, err := memberrepo.New(tx).IsOrganisationMember(ctx, memberrepo.IsOrganisationMemberParams{OrganisationID: orgID, UserID: target})
	if err != nil {
		return err
	}
	if member {
		return ErrAlreadyMember
	}
	return nil
}

// Invite 包含接收人在通知列表中可见的邀请资料。
type Invite struct {
	ID               string    `json:"id"`
	OrganisationName string    `json:"organisation_name"`
	InviterEmail     string    `json:"inviter_email"`
	CreatedAt        time.Time `json:"created_at"`
	ExpiresAt        time.Time `json:"expires_at"`
}

// Pending 以一次数据库查询的时间为准，按从新到旧列出该用户全部有效待处理邀请。
func (s *Service) Pending(ctx context.Context, userID pgtype.UUID) ([]Invite, error) {
	rows, err := inviterepo.New(s.pool).ListPendingInvites(ctx, userID)
	if err != nil {
		return nil, err
	}
	invites := make([]Invite, 0, len(rows))
	for _, row := range rows {
		invites = append(invites, Invite{
			ID: row.ID.String(), OrganisationName: row.OrganisationName, InviterEmail: row.InviterEmail,
			CreatedAt: row.CreatedAt.Time, ExpiresAt: row.ExpiresAt.Time,
		})
	}
	return invites, nil
}

// Respond 锁定接收人自己的邀请，在锁等待结束后判定到期，并原子提交处理结果和成员关系。
func (s *Service) Respond(ctx context.Context, userID, inviteID pgtype.UUID, accept bool) error {
	var expired bool
	// 过期状态需要提交，因此在提交成功后才向请求方返回过期错误。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := inviterepo.New(tx)
		invite, err := q.LockReceivedInvite(ctx, inviterepo.LockReceivedInviteParams{ID: inviteID, InviteeID: userID})
		if errors.Is(err, pgx.ErrNoRows) {
			return organisations.ErrNotFound
		}
		if err != nil {
			return err
		}
		switch invite.Status {
		case "expired":
			return ErrInviteExpired
		case "accepted", "declined":
			return ErrInviteHandled
		}
		decision := "declined"
		if accept {
			decision = "accepted"
		}
		status, err := q.ResolveReceivedInvite(ctx, inviterepo.ResolveReceivedInviteParams{Decision: decision, ID: inviteID, InviteeID: userID})
		if err != nil {
			return err
		}
		expired = status == "expired"
		if status == "accepted" {
			return memberrepo.New(tx).AddOrganisationMember(ctx, memberrepo.AddOrganisationMemberParams{
				OrganisationID: invite.OrganisationID, UserID: userID, RoleType: "member",
			})
		}
		return nil
	})
	if err != nil {
		return err
	}
	if expired {
		return ErrInviteExpired
	}
	return nil
}
