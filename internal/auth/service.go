// Package auth 实现用户注册、密码登录和短期访问令牌签发。
package auth

import (
	"context"
	"errors"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/postgres/userdb"
	"golang.org/x/crypto/bcrypt"
)

const tokenLifetime = 15 * time.Minute

var (
	errInvalidInput       = errors.New("邮箱或密码格式不合法")
	errEmailTaken         = errors.New("邮箱已注册")
	errUserGone           = errors.New("令牌对应的用户不存在")
	errInvalidCredentials = errors.New("邮箱或密码错误")
)

// Service 负责用户注册、密码校验和访问令牌签发。
type Service struct {
	users *userdb.Queries
	key   []byte
}

// NewService 校验签名密钥长度并创建用户服务。
func NewService(users *userdb.Queries, key []byte) (*Service, error) {
	if len(key) < 32 {
		return nil, errors.New("JWT 签名密钥不足 32 字节")
	}
	return &Service{users: users, key: key}, nil
}

// NormalizeEmail 统一注册、登录和站内邀请的邮箱表示，只接受单个纯邮箱地址。
func NormalizeEmail(raw string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(raw))
	if email == "" || len(email) > 254 {
		return "", errInvalidInput
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || addr.Name != "" {
		return "", errInvalidInput
	}
	return email, nil
}

// PublicUser 只包含可作为注册响应公开的字段。
type PublicUser struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"created_at"`
}

// CurrentUser 根据已验证的 UUID 查询公开字段，区分账号不存在和数据库故障。
func (s *Service) CurrentUser(ctx context.Context, id pgtype.UUID) (PublicUser, error) {
	row, err := s.users.GetPublicUserByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return PublicUser{}, errUserGone
	}
	if err != nil {
		return PublicUser{}, err
	}
	return PublicUser{ID: row.ID.String(), Email: row.Email, CreatedAt: row.CreatedAt.Time}, nil
}

// Register 先对原始密码生成哈希，再由单条 INSERT 和唯一约束裁决并发注册。
func (s *Service) Register(ctx context.Context, email, password string) (PublicUser, error) {
	email, err := NormalizeEmail(email)
	if err != nil || len(password) > 72 || utf8.RuneCountInString(password) < 8 {
		return PublicUser{}, errInvalidInput
	}
	if err := ctx.Err(); err != nil {
		return PublicUser{}, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return PublicUser{}, err
	}
	row, err := s.users.CreateUser(ctx, userdb.CreateUserParams{Email: email, PasswordHash: string(hash)})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "users_email_key" {
			return PublicUser{}, errEmailTaken
		}
		return PublicUser{}, err
	}
	return PublicUser{ID: row.ID.String(), Email: row.Email, CreatedAt: row.CreatedAt.Time}, nil
}

// AccessToken 是登录成功后交给客户端的短期凭据。
type AccessToken struct {
	Token     string `json:"access_token"`
	Type      string `json:"token_type"`
	ExpiresIn int64  `json:"expires_in"`
}

// Login 只读查询账号并比较原始密码；验证通过后以用户 UUID 为主体签发 HS256 令牌。
func (s *Service) Login(ctx context.Context, email, password string) (AccessToken, error) {
	email, err := NormalizeEmail(email)
	if err != nil {
		return AccessToken{}, err
	}
	if len(password) > 72 {
		return AccessToken{}, errInvalidCredentials
	}
	row, err := s.users.GetUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		return AccessToken{}, errInvalidCredentials
	}
	if err != nil {
		return AccessToken{}, err
	}
	if err := ctx.Err(); err != nil {
		return AccessToken{}, err
	}
	err = bcrypt.CompareHashAndPassword([]byte(row.PasswordHash), []byte(password))
	if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
		return AccessToken{}, errInvalidCredentials
	}
	if err != nil {
		return AccessToken{}, err
	}
	return issueToken(s.key, row.ID.String(), time.Now())
}
