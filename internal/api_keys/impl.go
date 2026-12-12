// Package apikeys 管理项目密钥并为外部事件写入验证项目身份。
package apikeys

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/api_keys/repo"
	projectrepo "github.com/nico-hua/hooklane/internal/projects/repo"
)

var (
	errInput     = errors.New("密钥名称、过期时间、资源标识或分页参数无效")
	errForbidden = errors.New("只有组织创建者可以管理项目密钥")
	errNotFound  = errors.New("请求的资源不存在")
)

// Service 使用进程持有的连接池管理和验证项目密钥。
type Service struct {
	pool *pgxpool.Pool
}

// NewService 复用 API 进程的连接池，不接管连接池的关闭。
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

type scope struct {
	userID, orgID, projectID pgtype.UUID
}

// keyInfo 只包含可以公开给项目创建者的元数据，不含密钥及其摘要。
type keyInfo struct {
	ID        string     `json:"id"`
	ProjectID string     `json:"project_id"`
	Name      string     `json:"name"`
	Prefix    string     `json:"key_prefix"`
	Status    string     `json:"status"`
	ExpiresAt *time.Time `json:"expires_at"`
	CreatedAt time.Time  `json:"created_at"`
}

type createdKey struct {
	keyInfo
	Key string `json:"key"`
}

type listedKey struct {
	keyInfo
	RevokedAt *time.Time `json:"revoked_at"`
}

// optionalTime 将数据库空时间映射为 JSON null。
func optionalTime(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	return &t.Time
}

// requireOwner 隐藏不可见的项目，只向项目所属组织的成员区分权限不足。
func requireOwner(role string, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errNotFound
	}
	if err != nil {
		return err
	}
	if role != "owner" {
		return errForbidden
	}
	return nil
}

// lockOwner 在管理写入事务内校验项目归属，锁定成员关系直到提交。
func lockOwner(ctx context.Context, tx pgx.Tx, sc scope) error {
	return requireOwner(projectrepo.New(tx).LockProjectMemberRole(ctx, projectrepo.LockProjectMemberRoleParams{
		OrganisationID: sc.orgID, ProjectID: sc.projectID, UserID: sc.userID,
	}))
}

// create 只将前缀和摘要写入数据库，事务提交成功后才交出一次性明文。
func (s *Service) create(ctx context.Context, sc scope, name string, expiresAt *time.Time) (createdKey, error) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 100 || strings.ContainsRune(name, 0) {
		return createdKey{}, errInput
	}
	prefix, raw, err := generateKey()
	if err != nil {
		return createdKey{}, err
	}
	params := repo.CreateAPIKeyParams{
		ProjectID: sc.projectID, Name: name, CreatedBy: sc.userID,
		KeyPrefix: prefix, KeyHash: digest(raw),
	}
	if expiresAt != nil {
		params.ExpiresAt = pgtype.Timestamptz{Time: *expiresAt, Valid: true}
	}
	var row repo.CreateAPIKeyRow
	// 等待成员锁期间也可能到期，过期时间由 INSERT 按数据库的实时时钟检查。
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockOwner(ctx, tx, sc); err != nil {
			return err
		}
		var err error
		row, err = repo.New(tx).CreateAPIKey(ctx, params)
		if errors.Is(err, pgx.ErrNoRows) {
			return errInput
		}
		return err
	})
	if err != nil {
		return createdKey{}, err
	}
	return createdKey{Key: raw, keyInfo: keyInfo{
		ID: row.ID.String(), ProjectID: sc.projectID.String(), Name: name, Prefix: prefix,
		Status: "active", CreatedAt: row.CreatedAt.Time, ExpiresAt: optionalTime(row.ExpiresAt),
	}}, nil
}

// list 在同一只读快照中校验创建者身份、统计总数并查询当前页。
func (s *Service) list(ctx context.Context, sc scope, limit int32, offset int64) ([]listedKey, int64, error) {
	var rows []repo.ListAPIKeysRow
	var total int64
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	// 只有通过权限检查后才允许统计密钥数量。
	err := pgx.BeginTxFunc(ctx, s.pool, options, func(tx pgx.Tx) error {
		q := repo.New(tx)
		if err := requireOwner(q.GetProjectRole(ctx, repo.GetProjectRoleParams{
			OrganisationID: sc.orgID, ProjectID: sc.projectID, UserID: sc.userID,
		})); err != nil {
			return err
		}
		var err error
		total, err = q.CountAPIKeys(ctx, sc.projectID)
		if err != nil || offset >= total {
			return err
		}
		rows, err = q.ListAPIKeys(ctx, repo.ListAPIKeysParams{
			ProjectID: sc.projectID, PageLimit: limit, PageOffset: offset,
		})
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	items := make([]listedKey, 0, len(rows))
	for _, row := range rows {
		items = append(items, listedKey{RevokedAt: optionalTime(row.RevokedAt), keyInfo: keyInfo{
			ID: row.ID.String(), ProjectID: row.ProjectID.String(), Name: row.Name, Prefix: row.KeyPrefix,
			Status: row.Status, CreatedAt: row.CreatedAt.Time, ExpiresAt: optionalTime(row.ExpiresAt),
		}})
	}
	return items, total, nil
}

// revoke 仅撤销指定项目下的密钥，重复操作保留第一次撤销的时间。
func (s *Service) revoke(ctx context.Context, sc scope, id pgtype.UUID) error {
	// UPDATE 与事件写入持有的共享行锁互斥，提交后后续写入无法通过复核。
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockOwner(ctx, tx, sc); err != nil {
			return err
		}
		n, err := repo.New(tx).RevokeAPIKey(ctx, repo.RevokeAPIKeyParams{ProjectID: sc.projectID, ID: id})
		if err != nil {
			return err
		}
		if n == 0 {
			return errNotFound
		}
		return nil
	})
}
