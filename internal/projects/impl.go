// Package projects 管理组织下的项目及其访问权限。
package projects

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	memberrepo "github.com/nico-hua/hooklane/internal/organisation_members/repo"
	projectrepo "github.com/nico-hua/hooklane/internal/projects/repo"
)

var (
	errNotFound         = errors.New("请求的资源不存在")
	errProjectInput     = errors.New("项目名称、资源标识或分页参数无效")
	errProjectForbidden = errors.New("只有组织创建者可以管理项目")
	errProjectNameTaken = errors.New("组织内已存在同名项目")
)

// Service 通过共享连接池执行项目查询与写入事务。
type Service struct {
	pool *pgxpool.Pool
}

// NewService 创建项目服务，连接池由调用方关闭。
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// Project 包含组织成员可以查看的项目字段，时间由数据库生成。
type Project struct {
	ID             string    `json:"id"`
	OrganisationID string    `json:"organisation_id"`
	Name           string    `json:"name"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// publicProject 将 sqlc 返回的一行转换成接口的项目表示。
func publicProject(row projectrepo.Project) Project {
	return Project{
		ID: row.ID.String(), OrganisationID: row.OrganisationID.String(), Name: row.Name,
		CreatedAt: row.CreatedAt.Time, UpdatedAt: row.UpdatedAt.Time,
	}
}

// SaveProject 在事务内锁定操作者的成员关系并校验角色；projectID 为空时创建，否则仅在指定组织内改名。
func (s *Service) SaveProject(ctx context.Context, userID, orgID pgtype.UUID, projectID *pgtype.UUID, rawName string) (Project, error) {
	name := strings.TrimSpace(rawName)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 100 || strings.ContainsRune(name, 0) {
		return Project{}, errProjectInput
	}
	var row projectrepo.Project
	// 持有成员行共享锁直到提交，角色变更或成员移除须等待本次写入结束。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := projectrepo.New(tx)
		scope := projectrepo.LockProjectMemberRoleParams{OrganisationID: orgID, UserID: userID}
		if projectID != nil {
			scope.ProjectID = *projectID
		}
		role, err := q.LockProjectMemberRole(ctx, scope)
		if err != nil {
			return err
		}
		if role != "owner" {
			return errProjectForbidden
		}
		if projectID == nil {
			row, err = q.CreateProject(ctx, projectrepo.CreateProjectParams{OrganisationID: orgID, Name: name})
		} else {
			row, err = q.RenameProject(ctx, projectrepo.RenameProjectParams{OrganisationID: orgID, ID: *projectID, Name: name})
		}
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Project{}, errNotFound
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "projects_organisation_name_key" {
			return Project{}, errProjectNameTaken
		}
		return Project{}, err
	}
	return publicProject(row), nil
}

// Projects 在同一只读快照中验证成员身份并读取组织的项目分页与总数。
func (s *Service) Projects(ctx context.Context, userID, orgID pgtype.UUID, limit int32, offset int64) ([]Project, int64, error) {
	if limit < 1 || limit > 100 || offset < 0 {
		return nil, 0, errProjectInput
	}
	var rows []projectrepo.Project
	var total int64
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	// 只有组织成员可以获知项目数量，偏移量越界时仍返回总数和空数组。
	err := pgx.BeginTxFunc(ctx, s.pool, options, func(tx pgx.Tx) error {
		member, err := memberrepo.New(tx).IsOrganisationMember(ctx, memberrepo.IsOrganisationMemberParams{OrganisationID: orgID, UserID: userID})
		if err != nil {
			return err
		}
		if !member {
			return errNotFound
		}
		q := projectrepo.New(tx)
		total, err = q.CountProjects(ctx, orgID)
		if err != nil || offset >= total {
			return err
		}
		rows, err = q.ListProjects(ctx, projectrepo.ListProjectsParams{OrganisationID: orgID, PageLimit: limit, PageOffset: offset})
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	projects := make([]Project, 0, len(rows))
	for _, row := range rows {
		projects = append(projects, publicProject(row))
	}
	return projects, total, nil
}

// GetProject 用一次查询同时匹配组织、项目及访问者的成员关系，跨组织访问返回资源不存在。
func (s *Service) GetProject(ctx context.Context, userID, orgID, projectID pgtype.UUID) (Project, error) {
	row, err := projectrepo.New(s.pool).GetVisibleProject(ctx, projectrepo.GetVisibleProjectParams{
		OrganisationID: orgID, ID: projectID, UserID: userID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Project{}, errNotFound
	}
	if err != nil {
		return Project{}, err
	}
	return publicProject(row), nil
}
