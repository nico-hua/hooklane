// Package subscriptions 管理端点订阅的事件类型和独立启停状态。
package subscriptions

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	endpointrepo "github.com/nico-hua/hooklane/internal/endpoints/repo"
	"github.com/nico-hua/hooklane/internal/subscriptions/repo"
)

var (
	errInput     = errors.New("订阅字段或资源标识无效")
	errNotFound  = errors.New("请求的资源不存在")
	errForbidden = errors.New("只有组织创建者可以管理订阅")
	errExists    = errors.New("该端点已配置订阅")
)

// Service 使用进程共享的连接池读写订阅。
type Service struct {
	pool *pgxpool.Pool
}

// NewService 创建订阅服务，连接池由调用方关闭。
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// Subscription 是端点详情页使用的订阅配置。
type Subscription struct {
	ID         string    `json:"id"`
	EndpointID string    `json:"endpoint_id"`
	EventTypes []string  `json:"event_types"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type scope struct {
	userID, orgID, projectID, endpointID pgtype.UUID
}

// changes 用 nil 数组和空状态表示 PATCH 中省略的字段。
type changes struct {
	eventTypes []string
	status     string
}

// normalizeEventTypes 按原顺序去除首尾空白，保留大小写，只有单独的星号能表示全量订阅。
func normalizeEventTypes(values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, errInput
	}
	seen := make(map[string]bool, len(values))
	for i, raw := range values {
		value := strings.TrimSpace(raw)
		if value == "" || seen[value] || strings.ContainsRune(value, 0) {
			return nil, errInput
		}
		if strings.Contains(value, "*") && (value != "*" || len(values) != 1) {
			return nil, errInput
		}
		seen[value] = true
		values[i] = value
	}
	return values, nil
}

// get 在一次查询中校验完整路径和成员身份，只有可见端点尚未配置订阅时才返回空值。
func (s *Service) get(ctx context.Context, sc scope) (*Subscription, error) {
	row, err := repo.New(s.pool).GetVisibleSubscription(ctx, repo.GetVisibleSubscriptionParams{
		OrganisationID: sc.orgID, UserID: sc.userID, ProjectID: sc.projectID, EndpointID: sc.endpointID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	if !row.ID.Valid {
		return nil, nil
	}
	return &Subscription{
		ID: row.ID.String(), EndpointID: row.EndpointID.String(),
		EventTypes: row.EventTypes, Status: row.Status.String,
		CreatedAt: row.CreatedAt.Time, UpdatedAt: row.UpdatedAt.Time,
	}, nil
}

// save 在同一事务中核对端点归属、锁定成员和项目并写入订阅，唯一约束裁决并发创建。
func (s *Service) save(ctx context.Context, sc scope, input changes, create bool) (Subscription, error) {
	var row repo.Subscription
	// 权限检查与持久化共享事务，端点停用时仍允许配置订阅。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		role, err := endpointrepo.New(tx).LockEndpointMemberRole(ctx, endpointrepo.LockEndpointMemberRoleParams{
			OrganisationID: sc.orgID, UserID: sc.userID, ProjectID: sc.projectID, EndpointID: sc.endpointID,
		})
		if err != nil {
			return err
		}
		if role != "owner" {
			return errForbidden
		}
		q := repo.New(tx)
		if create {
			row, err = q.CreateSubscription(ctx, repo.CreateSubscriptionParams{
				EndpointID: sc.endpointID, EventTypes: input.eventTypes,
			})
		} else {
			row, err = q.UpdateSubscription(ctx, repo.UpdateSubscriptionParams{
				EndpointID: sc.endpointID, EventTypes: input.eventTypes,
				Status: pgtype.Text{String: input.status, Valid: input.status != ""},
			})
		}
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Subscription{}, errNotFound
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "subscriptions_endpoint_id_key" {
			return Subscription{}, errExists
		}
		return Subscription{}, err
	}
	return Subscription{
		ID: row.ID.String(), EndpointID: row.EndpointID.String(),
		EventTypes: row.EventTypes, Status: row.Status,
		CreatedAt: row.CreatedAt.Time, UpdatedAt: row.UpdatedAt.Time,
	}, nil
}
