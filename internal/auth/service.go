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
	"github.com/nico-hua/hooklane/internal/postgres/userdb"
	"golang.org/x/crypto/bcrypt"
)

const tokenLifetime = 15 * time.Minute

var (
	errInvalidInput       = errors.New("邮箱或密码格式不合法")
	errEmailTaken         = errors.New("邮箱已注册")
	errInvalidCredentials = errors.New("邮箱或密码错误")
)

// Service 负责用户注册、密码校验和访问令牌签发。
type Service struct {
	users           *userdb.Queries
	key             []byte
	missingUserHash []byte
}

// NewService 创建用户服务；预生成的占位哈希用于不存在的账号，避免直接跳过密码比较。
func NewService(users *userdb.Queries, key []byte) (*Service, error) {
	if len(key) < 32 {
		return nil, errors.New("JWT 签名密钥不足 32 字节")
	}
	dummy, err := bcrypt.GenerateFromPassword([]byte("unused account"), bcrypt.DefaultCost)
	if err != nil {
		return nil, errors.New("无法初始化密码校验")
	}
	return &Service{users: users, key: key, missingUserHash: dummy}, nil
}

// normalizeEmail 统一注册与登录的邮箱表示，只接受单个纯邮箱地址。
func normalizeEmail(raw string) (string, error) {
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

// Register 先对原始密码生成哈希，再由单条 INSERT 和唯一约束裁决并发注册。
func (s *Service) Register(ctx context.Context, email, password string) (PublicUser, error) {
	email, err := normalizeEmail(email)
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
	email, err := normalizeEmail(email)
	if err != nil {
		return AccessToken{}, err
	}
	if len(password) > 72 {
		return AccessToken{}, errInvalidCredentials
	}
	row, err := s.users.GetUserByEmail(ctx, email)
	missing := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !missing {
		return AccessToken{}, err
	}
	hash := []byte(row.PasswordHash)
	if missing {
		hash = s.missingUserHash
	}
	if err := ctx.Err(); err != nil {
		return AccessToken{}, err
	}
	err = bcrypt.CompareHashAndPassword(hash, []byte(password))
	if missing || errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
		return AccessToken{}, errInvalidCredentials
	}
	if err != nil {
		return AccessToken{}, err
	}
	return issueToken(s.key, row.ID.String(), time.Now())
}
