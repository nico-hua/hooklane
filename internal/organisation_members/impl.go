// Package organisationmembers 提供组织成员名单及移除成员的操作。
package organisationmembers

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	memberrepo "github.com/nico-hua/hooklane/internal/organisation_members/repo"
	"github.com/nico-hua/hooklane/internal/organisations"
)

// ErrOwnerProtected 表示不能移除组织所有者。
var ErrOwnerProtected = errors.New("不能移除组织所有者")

// Service 以调用方提供的共享连接池执行成员用例，连接池由调用方关闭。
type Service struct {
	pool *pgxpool.Pool
}

// NewService 创建成员服务，连接按请求从池中获取。
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// Member 包含组织成员对本组织其他成员公开的资料。
type Member struct {
	UserID   string `json:"user_id"`
	Email    string `json:"email"`
	RoleType string `json:"role_type"`
}

// Members 在同一查询中校验成员资格并读取名册，保证权限和数据使用同一份数据库快照。
func (s *Service) Members(ctx context.Context, userID, orgID pgtype.UUID) ([]Member, error) {
	rows, err := memberrepo.New(s.pool).ListOrganisationMembers(ctx, memberrepo.ListOrganisationMembersParams{
		OrganisationID: orgID, ViewerID: userID,
	})
	if err != nil {
		return nil, err
	}
	// 成员至少能看到自己，空结果表示该组织在调用者的范围内不存在。
	if len(rows) == 0 {
		return nil, organisations.ErrNotFound
	}
	members := make([]Member, 0, len(rows))
	for _, row := range rows {
		members = append(members, Member{UserID: row.UserID.String(), Email: row.Email, RoleType: row.RoleType})
	}
	return members, nil
}

// RemoveMember 串行化同一组织的移除和发邀操作，仅删除指定普通成员在该组织的成员关系。
func (s *Service) RemoveMember(ctx context.Context, userID, orgID, targetID pgtype.UUID) error {
	// 持有组织锁直到提交，使移除后到达的邀请能够看到最新的成员资格。
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := organisations.LockOwnedOrganisation(ctx, tx, userID, orgID); err != nil {
			return err
		}
		if targetID == userID {
			return ErrOwnerProtected
		}
		count, err := memberrepo.New(tx).RemoveOrganisationMember(ctx, memberrepo.RemoveOrganisationMemberParams{
			OrganisationID: orgID, OwnerID: userID, TargetID: targetID,
		})
		if err != nil {
			return err
		}
		if count == 0 {
			return organisations.ErrNotFound
		}
		return nil
	})
}
