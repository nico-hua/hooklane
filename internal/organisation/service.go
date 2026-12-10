// Package organisation 管理组织、成员关系和限时邀请。
package organisation

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/auth"
	"github.com/nico-hua/hooklane/internal/postgres/userdb"
)

var (
	// ErrInvalidInput 表示组织名称或受邀邮箱格式无效。
	ErrInvalidInput = errors.New("组织名称或邮箱格式不合法")
	// ErrOwnerExists 表示用户已有自己创建的组织。
	ErrOwnerExists = errors.New("每位用户最多创建一个组织")
	// ErrForbidden 表示当前成员没有管理成员的权限。
	ErrForbidden = errors.New("只有组织所有者可以管理成员")
	// ErrOwnerProtected 表示不能移除组织所有者。
	ErrOwnerProtected = errors.New("不能移除组织所有者")
	// ErrNotFound 表示组织、成员或邀请在当前用户的范围内不存在。
	ErrNotFound = errors.New("请求的资源不存在")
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

// Service 以调用方提供的共享连接池执行组织用例，连接池由调用方关闭。
type Service struct {
	pool *pgxpool.Pool
}

// NewService 创建组织服务，连接按请求从池中获取。
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// Organisation 包含组织标识、显示名称和当前用户在组织内的角色。
type Organisation struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	RoleType string `json:"role_type"`
}

// Create 在同一事务中创建组织和所有者成员记录，由唯一约束裁决并发创建。
func (s *Service) Create(ctx context.Context, userID pgtype.UUID, name string) (Organisation, error) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 100 || strings.ContainsRune(name, 0) {
		return Organisation{}, ErrInvalidInput
	}
	var org Organisation
	// 只有两行都写入成功才提交，成员写入失败会撤销组织记录。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := userdb.New(tx)
		row, err := q.CreateOrganisation(ctx, userdb.CreateOrganisationParams{Name: name, OwnerID: userID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrOwnerExists
		}
		if err != nil {
			return err
		}
		org = Organisation{ID: row.ID.String(), Name: row.Name, RoleType: "owner"}
		return q.AddOrganisationMember(ctx, userdb.AddOrganisationMemberParams{
			OrganisationID: row.ID, UserID: userID, RoleType: "owner",
		})
	})
	if err != nil {
		return Organisation{}, err
	}
	return org, nil
}

// List 按加入时间和组织 ID 稳定列出当前用户的全部组织。
func (s *Service) List(ctx context.Context, userID pgtype.UUID) ([]Organisation, error) {
	rows, err := userdb.New(s.pool).ListOrganisations(ctx, userID)
	if err != nil {
		return nil, err
	}
	orgs := make([]Organisation, 0, len(rows))
	for _, row := range rows {
		orgs = append(orgs, Organisation{ID: row.ID.String(), Name: row.Name, RoleType: row.RoleType})
	}
	return orgs, nil
}

// Member 包含组织成员对本组织其他成员公开的资料。
type Member struct {
	UserID   string `json:"user_id"`
	Email    string `json:"email"`
	RoleType string `json:"role_type"`
}

// Members 在同一查询中校验成员资格并读取名册，保证权限和数据使用同一份数据库快照。
func (s *Service) Members(ctx context.Context, userID, orgID pgtype.UUID) ([]Member, error) {
	rows, err := userdb.New(s.pool).ListOrganisationMembers(ctx, userdb.ListOrganisationMembersParams{
		OrganisationID: orgID, ViewerID: userID,
	})
	if err != nil {
		return nil, err
	}
	// 成员至少能看到自己，空结果表示该组织在调用者的范围内不存在。
	if len(rows) == 0 {
		return nil, ErrNotFound
	}
	members := make([]Member, 0, len(rows))
	for _, row := range rows {
		members = append(members, Member{UserID: row.UserID.String(), Email: row.Email, RoleType: row.RoleType})
	}
	return members, nil
}

// lockOwnedOrganisation 在当前事务中锁定可见组织，并按数据库中的所有者身份授权。
func lockOwnedOrganisation(ctx context.Context, q *userdb.Queries, userID, orgID pgtype.UUID) error {
	owner, err := q.LockVisibleOrganisation(ctx, userdb.LockVisibleOrganisationParams{ID: orgID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if owner != userID {
		return ErrForbidden
	}
	return nil
}

// RemoveMember 串行化同一组织的移除和发邀操作，仅删除指定普通成员在该组织的成员关系。
func (s *Service) RemoveMember(ctx context.Context, userID, orgID, targetID pgtype.UUID) error {
	// 持有组织锁直到提交，使移除后到达的邀请能够看到最新的成员资格。
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := userdb.New(tx)
		if err := lockOwnedOrganisation(ctx, q, userID, orgID); err != nil {
			return err
		}
		if targetID == userID {
			return ErrOwnerProtected
		}
		count, err := q.RemoveOrganisationMember(ctx, userdb.RemoveOrganisationMemberParams{
			OrganisationID: orgID, OwnerID: userID, TargetID: targetID,
		})
		if err != nil {
			return err
		}
		if count == 0 {
			return ErrNotFound
		}
		return nil
	})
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
		q := userdb.New(tx)
		if err := lockOwnedOrganisation(ctx, q, userID, orgID); err != nil {
			return err
		}
		normalizedEmail, err := auth.NormalizeEmail(email)
		if err != nil {
			return ErrInvalidInput
		}
		target, err := q.GetInviteeByEmail(ctx, normalizedEmail)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrEmailNotFound
		}
		if err != nil {
			return err
		}
		if target == userID {
			return ErrSelfInvite
		}
		if err := checkInviteTarget(ctx, q, orgID, target); err != nil {
			return err
		}
		inviteID, err = q.CreateOrganisationInvite(ctx, userdb.CreateOrganisationInviteParams{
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
func checkInviteTarget(ctx context.Context, q *userdb.Queries, orgID, target pgtype.UUID) error {
	pending, err := q.LockPendingInvite(ctx, userdb.LockPendingInviteParams{OrganisationID: orgID, InviteeID: target})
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
	member, err := q.IsOrganisationMember(ctx, userdb.IsOrganisationMemberParams{OrganisationID: orgID, UserID: target})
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
	rows, err := userdb.New(s.pool).ListPendingInvites(ctx, userID)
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
		q := userdb.New(tx)
		invite, err := q.LockReceivedInvite(ctx, userdb.LockReceivedInviteParams{ID: inviteID, InviteeID: userID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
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
		status, err := q.ResolveReceivedInvite(ctx, userdb.ResolveReceivedInviteParams{Decision: decision, ID: inviteID, InviteeID: userID})
		if err != nil {
			return err
		}
		expired = status == "expired"
		if status == "accepted" {
			return q.AddOrganisationMember(ctx, userdb.AddOrganisationMemberParams{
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
