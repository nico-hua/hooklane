// Package organisations 管理组织的创建、列表和所有者授权。
package organisations

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	memberrepo "github.com/nico-hua/hooklane/internal/organisation_members/repo"
	orgrepo "github.com/nico-hua/hooklane/internal/organisations/repo"
)

var (
	// ErrInvalidInput 表示组织名称或受邀邮箱格式无效。
	ErrInvalidInput = errors.New("组织名称或邮箱格式不合法")
	// ErrOwnerExists 表示用户已有自己创建的组织。
	ErrOwnerExists = errors.New("每位用户最多创建一个组织")
	// ErrForbidden 表示当前成员没有管理成员的权限。
	ErrForbidden = errors.New("只有组织所有者可以管理成员")
	// ErrNotFound 表示组织、成员或邀请在当前用户的范围内不存在。
	ErrNotFound = errors.New("请求的资源不存在")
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
		q := orgrepo.New(tx)
		row, err := q.CreateOrganisation(ctx, orgrepo.CreateOrganisationParams{Name: name, OwnerID: userID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrOwnerExists
		}
		if err != nil {
			return err
		}
		org = Organisation{ID: row.ID.String(), Name: row.Name, RoleType: "owner"}
		return memberrepo.New(tx).AddOrganisationMember(ctx, memberrepo.AddOrganisationMemberParams{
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
	rows, err := orgrepo.New(s.pool).ListOrganisations(ctx, userID)
	if err != nil {
		return nil, err
	}
	orgs := make([]Organisation, 0, len(rows))
	for _, row := range rows {
		orgs = append(orgs, Organisation{ID: row.ID.String(), Name: row.Name, RoleType: row.RoleType})
	}
	return orgs, nil
}

// LockOwnedOrganisation 在当前事务中锁定可见组织，并按数据库中的所有者身份授权。
func LockOwnedOrganisation(ctx context.Context, tx pgx.Tx, userID, orgID pgtype.UUID) error {
	owner, err := orgrepo.New(tx).LockVisibleOrganisation(ctx, orgrepo.LockVisibleOrganisationParams{ID: orgID, UserID: userID})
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
