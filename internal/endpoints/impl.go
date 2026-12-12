// Package endpoints 管理项目下的端点配置及其组织访问权限。
package endpoints

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/endpoints/repo"
	projectrepo "github.com/nico-hua/hooklane/internal/projects/repo"
)

var (
	errNotFound  = errors.New("请求的资源不存在")
	errInput     = errors.New("端点字段、资源标识或分页参数无效")
	errForbidden = errors.New("只有组织创建者可以管理端点")
	errNameTaken = errors.New("项目内已存在同名端点")
)

// Service 使用调用方持有的共享连接池执行端点查询与写入。
type Service struct {
	pool *pgxpool.Pool
}

// NewService 创建端点服务，连接池的关闭由调用方负责。
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// Endpoint 是组织成员可查看的端点配置。
type Endpoint struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"project_id"`
	Name        string    `json:"name"`
	TargetURL   string    `json:"target_url"`
	Description string    `json:"description"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// publicEndpoint 将数据库行转换为接口返回的公开字段。
func publicEndpoint(row repo.Endpoint) Endpoint {
	return Endpoint{
		ID: row.ID.String(), ProjectID: row.ProjectID.String(), Name: row.Name, TargetURL: row.TargetUrl,
		Description: row.Description, Status: row.Status, CreatedAt: row.CreatedAt.Time, UpdatedAt: row.UpdatedAt.Time,
	}
}

// scope 包含当前认证用户和路径中的资源标识，集合路由的 endpointID 为空。
type scope struct {
	userID, orgID, projectID, endpointID pgtype.UUID
}

// optionalText 将缺省字段转换为 SQL NULL，显式空串仍是有效文本。
func optionalText(value *string) pgtype.Text {
	if value == nil {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *value, Valid: true}
}

// save 在同一事务中验证完整归属、锁定项目及成员角色，再创建或仅更新请求指定的列。
func (s *Service) save(ctx context.Context, sc scope, changes fields) (Endpoint, error) {
	var row repo.Endpoint
	// 共享锁使成员资格和项目归属在提交前保持有效，更新使用数据库中的最新行值。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := repo.New(tx)
		role, err := q.LockEndpointMemberRole(ctx, repo.LockEndpointMemberRoleParams{
			OrganisationID: sc.orgID, ProjectID: sc.projectID, UserID: sc.userID, EndpointID: sc.endpointID,
		})
		if err != nil {
			return err
		}
		if role != "owner" {
			return errForbidden
		}
		if sc.endpointID.Valid {
			row, err = q.UpdateEndpoint(ctx, repo.UpdateEndpointParams{
				ProjectID: sc.projectID, ID: sc.endpointID, Name: optionalText(changes.name), TargetUrl: optionalText(changes.targetURL),
				Description: optionalText(changes.description), Status: optionalText(changes.status),
			})
		} else {
			row, err = q.CreateEndpoint(ctx, repo.CreateEndpointParams{
				ProjectID: sc.projectID, Name: *changes.name, TargetUrl: *changes.targetURL, Description: optionalText(changes.description).String,
			})
		}
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Endpoint{}, errNotFound
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "endpoints_project_name_key" {
			return Endpoint{}, errNameTaken
		}
		return Endpoint{}, err
	}
	return publicEndpoint(row), nil
}

// list 在同一只读快照中确认项目可见性并读取端点分页与总数，包含已停用端点。
func (s *Service) list(ctx context.Context, sc scope, limit int32, offset int64) ([]Endpoint, int64, error) {
	var rows []repo.Endpoint
	var total int64
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	// 项目可见时才执行列表查询，保证空项目与不可见项目的响应不同。
	err := pgx.BeginTxFunc(ctx, s.pool, options, func(tx pgx.Tx) error {
		_, err := projectrepo.New(tx).GetVisibleProject(ctx, projectrepo.GetVisibleProjectParams{
			OrganisationID: sc.orgID, ID: sc.projectID, UserID: sc.userID,
		})
		if err != nil {
			return err
		}
		q := repo.New(tx)
		total, err = q.CountEndpoints(ctx, sc.projectID)
		if err != nil || offset >= total {
			return err
		}
		rows, err = q.ListEndpoints(ctx, repo.ListEndpointsParams{ProjectID: sc.projectID, PageLimit: limit, PageOffset: offset})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, errNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	items := make([]Endpoint, 0, len(rows))
	for _, row := range rows {
		items = append(items, publicEndpoint(row))
	}
	return items, total, nil
}

// get 用一次查询同时验证端点、项目、组织及访问者的成员关系。
func (s *Service) get(ctx context.Context, sc scope) (Endpoint, error) {
	row, err := repo.New(s.pool).GetVisibleEndpoint(ctx, repo.GetVisibleEndpointParams{
		OrganisationID: sc.orgID, ProjectID: sc.projectID, ID: sc.endpointID, UserID: sc.userID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Endpoint{}, errNotFound
	}
	if err != nil {
		return Endpoint{}, err
	}
	return publicEndpoint(row), nil
}
