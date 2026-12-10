// Package users 管理用户记录、登录凭据查询和邮箱规范化。
package users

import (
	"context"
	"errors"
	"net/mail"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/users/repo"
)

// ErrEmailTaken 表示规范化后的邮箱已被注册。
var ErrEmailTaken = errors.New("邮箱已注册")

var errInvalidEmail = errors.New("邮箱格式不合法")

// Service 在调用方提供的连接池或事务上读写用户记录。
type Service struct {
	queries *repo.Queries
}

// NewService 绑定连接池或事务，资源的关闭和提交均由调用方负责。
func NewService(db repo.DBTX) *Service {
	return &Service{queries: repo.New(db)}
}

// PublicUser 包含注册响应和当前用户资料可以公开的字段。
type PublicUser struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"created_at"`
}

// NormalizeEmail 统一注册、登录和邀请使用的邮箱，只接受单个纯邮箱地址。
func NormalizeEmail(raw string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(raw))
	if email == "" || len(email) > 254 {
		return "", errInvalidEmail
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || addr.Name != "" {
		return "", errInvalidEmail
	}
	return email, nil
}

// Create 保存规范化邮箱和密码哈希，以数据库唯一约束裁决并发注册。
func (s *Service) Create(ctx context.Context, email, passwordHash string) (PublicUser, error) {
	row, err := s.queries.CreateUser(ctx, repo.CreateUserParams{Email: email, PasswordHash: passwordHash})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "users_email_key" {
			return PublicUser{}, ErrEmailTaken
		}
		return PublicUser{}, err
	}
	return PublicUser{ID: row.ID.String(), Email: row.Email, CreatedAt: row.CreatedAt.Time}, nil
}

// GetLoginCredentials 按规范化邮箱读取登录所需的用户标识与密码哈希，账号不存在时返回 pgx.ErrNoRows。
func (s *Service) GetLoginCredentials(ctx context.Context, email string) (id, passwordHash string, err error) {
	row, err := s.queries.GetUserByEmail(ctx, email)
	if err != nil {
		return "", "", err
	}
	return row.ID.String(), row.PasswordHash, nil
}

// GetPublicUserByID 读取可公开的用户资料，账号不存在时返回 pgx.ErrNoRows。
func (s *Service) GetPublicUserByID(ctx context.Context, id pgtype.UUID) (PublicUser, error) {
	row, err := s.queries.GetPublicUserByID(ctx, id)
	if err != nil {
		return PublicUser{}, err
	}
	return PublicUser{ID: row.ID.String(), Email: row.Email, CreatedAt: row.CreatedAt.Time}, nil
}

// GetInviteeByEmail 按规范化邮箱定位受邀人，服务绑定邀请事务时使用同一事务查询。
func (s *Service) GetInviteeByEmail(ctx context.Context, email string) (pgtype.UUID, error) {
	return s.queries.GetInviteeByEmail(ctx, email)
}
