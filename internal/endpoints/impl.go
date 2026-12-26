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
	"github.com/nico-hua/hooklane/internal/circuitbreaker"
	"github.com/nico-hua/hooklane/internal/endpoint_secrets"
	"github.com/nico-hua/hooklane/internal/endpoints/repo"
	projectrepo "github.com/nico-hua/hooklane/internal/projects/repo"
)

var (
	errBreakerUnavailable = errors.New("熔断状态暂不可用")
	errNotFound           = errors.New("请求的资源不存在")
	errInput              = errors.New("端点字段、资源标识或分页参数无效")
	errForbidden          = errors.New("只有组织创建者可以管理端点")
	errNameTaken          = errors.New("项目内已存在同名端点")
)

// Service 使用调用方持有的共享连接池执行端点查询与写入。
type Service struct {
	pool    *pgxpool.Pool
	secrets *endpointsecrets.Service
	breaker circuitbreaker.Reader
}

// NewService 创建端点服务，连接池的关闭由调用方负责。
func NewService(pool *pgxpool.Pool, secrets *endpointsecrets.Service, breaker circuitbreaker.Reader) *Service {
	return &Service{pool: pool, secrets: secrets, breaker: breaker}
}

// Endpoint 是组织成员可查看的端点配置。
type Endpoint struct {
	MaxConcurrency        int32     `json:"max_concurrency"`
	CircuitBreakerEnabled bool      `json:"circuit_breaker_enabled"`
	SigningEnabled        bool      `json:"signing_enabled"`
	RateLimit             int32     `json:"rate_limit"`
	RateLimitBurst        int32     `json:"rate_limit_burst"`
	ID                    string    `json:"id"`
	ProjectID             string    `json:"project_id"`
	Name                  string    `json:"name"`
	TargetURL             string    `json:"target_url"`
	Description           string    `json:"description"`
	Status                string    `json:"status"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

// publicEndpoint 将数据库行转换为接口返回的公开字段。
func publicEndpoint(row repo.Endpoint, enabled bool) Endpoint {
	return Endpoint{
		ID: row.ID.String(), ProjectID: row.ProjectID.String(), Name: row.Name,
		TargetURL: row.TargetUrl, Description: row.Description, Status: row.Status,
		RateLimit: row.RateLimit, RateLimitBurst: row.RateLimitBurst, MaxConcurrency: row.MaxConcurrency,
		CircuitBreakerEnabled: row.CircuitBreakerEnabled, SigningEnabled: enabled, CreatedAt: row.CreatedAt.Time, UpdatedAt: row.UpdatedAt.Time,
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

// withOwner 在同一事务中锁定成员和项目，验证路径归属，写入和密钥初始化共享权限检查。
func (s *Service) withOwner(ctx context.Context, sc scope, write func(pgx.Tx) error) error {
	// 共享锁使成员资格和项目归属在提交前保持有效。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		role, err := repo.New(tx).LockEndpointMemberRole(ctx, repo.LockEndpointMemberRoleParams{
			OrganisationID: sc.orgID, ProjectID: sc.projectID, UserID: sc.userID, EndpointID: sc.endpointID,
		})
		if err != nil {
			return err
		}
		if role != "owner" {
			return errForbidden
		}
		return write(tx)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return errNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case pgErr.Code == "23505" && pgErr.ConstraintName == "endpoints_project_name_key":
			return errNameTaken
		case pgErr.Code == "23514" && (pgErr.ConstraintName == "endpoints_rate_limit_check" || pgErr.ConstraintName == "endpoints_max_concurrency_check"):
			return errInput
		}
	}
	return err
}

// createdEndpoint 仅用于创建响应，列表、详情和更新均使用不含密钥的 Endpoint。
type createdEndpoint struct {
	Endpoint
	Secret string `json:"secret"`
}

// create 将新端点和密钥一起提交，提交失败不返回明文。
func (s *Service) create(ctx context.Context, sc scope, changes fields) (createdEndpoint, error) {
	var item createdEndpoint
	// 密钥绑定数据库为端点分配的 UUID。
	err := s.withOwner(ctx, sc, func(tx pgx.Tx) error {
		row, err := repo.New(tx).CreateEndpoint(ctx, repo.CreateEndpointParams{
			ProjectID: sc.projectID, Name: *changes.name, TargetUrl: *changes.targetURL, Description: optionalText(changes.description).String,
			RateLimit: changes.rateLimit.Int32, RateLimitBurst: changes.burst.Int32,
			CircuitBreakerEnabled: changes.breaker.Bool, MaxConcurrency: changes.maxConcurrency.Int32,
		})
		if err != nil {
			return err
		}
		item.Endpoint = publicEndpoint(row, true)
		item.Secret, err = s.secrets.Create(ctx, tx, row.ID)
		return err
	})
	if err != nil {
		return createdEndpoint{}, err
	}
	return item, nil
}

// initializeSecret 为历史端点首次启用签名，唯一约束裁决并发写入。
func (s *Service) initializeSecret(ctx context.Context, sc scope) (string, error) {
	var secret string
	// 先确认当前用户拥有路径中的端点，再尝试插入。
	err := s.withOwner(ctx, sc, func(tx pgx.Tx) error {
		var err error
		secret, err = s.secrets.Create(ctx, tx, sc.endpointID)
		return err
	})
	if err != nil {
		return "", err
	}
	return secret, nil
}

// update 仅修改请求中明确指定的公开字段，保持签名密钥不变。
func (s *Service) update(ctx context.Context, sc scope, changes fields) (Endpoint, error) {
	var item Endpoint
	// 在更新事务中读取签名状态，无需读取密文。
	err := s.withOwner(ctx, sc, func(tx pgx.Tx) error {
		q := repo.New(tx)
		row, err := q.UpdateEndpoint(ctx, repo.UpdateEndpointParams{
			ProjectID: sc.projectID, ID: sc.endpointID, Name: optionalText(changes.name), TargetUrl: optionalText(changes.targetURL),
			Description: optionalText(changes.description), Status: optionalText(changes.status),
			RateLimit: changes.rateLimit, RateLimitBurst: changes.burst,
			CircuitBreakerEnabled: changes.breaker, MaxConcurrency: changes.maxConcurrency,
		})
		if err != nil {
			return err
		}
		enabled, err := q.HasEndpointSecret(ctx, row.ID)
		if err != nil {
			return err
		}
		item = publicEndpoint(row, enabled)
		return nil
	})
	return item, err
}

// list 在同一只读快照中确认项目可见性并读取端点分页与总数，包含已停用端点。
func (s *Service) list(ctx context.Context, sc scope, limit int32, offset int64) ([]Endpoint, int64, error) {
	var rows []repo.ListEndpointsRow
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
		items = append(items, publicEndpoint(row.Endpoint, row.SigningEnabled))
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
	return publicEndpoint(row.Endpoint, row.SigningEnabled), nil
}

// breakerStatus 使用 PostgreSQL 开关和 Redis 实时统计组装只读响应。
type breakerStatus struct {
	Enabled bool `json:"enabled"`
	circuitbreaker.Snapshot
}

// status 先按组织、项目和成员授权，再用数据库返回的标准端点 ID 查询，禁用时不访问 Redis。
func (s *Service) status(ctx context.Context, sc scope) (breakerStatus, error) {
	ep, err := s.get(ctx, sc)
	if err != nil {
		return breakerStatus{}, err
	}
	if !ep.CircuitBreakerEnabled {
		return breakerStatus{Snapshot: circuitbreaker.Snapshot{State: "closed"}}, nil
	}
	snapshot, err := s.breaker.Status(ctx, ep.ID)
	if err != nil {
		return breakerStatus{}, errBreakerUnavailable
	}
	return breakerStatus{Enabled: true, Snapshot: snapshot}, nil
}
