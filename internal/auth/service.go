// Package auth 实现用户注册、密码登录和短期访问令牌签发。
package auth

import (
	"context"
	"errors"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/users"
	"golang.org/x/crypto/bcrypt"
)

const tokenLifetime = 24 * time.Hour

var (
	errInvalidInput       = errors.New("邮箱或密码格式不合法")
	errUserGone           = errors.New("令牌对应的用户不存在")
	errInvalidCredentials = errors.New("邮箱或密码错误")
)

// Service 负责用户注册、密码校验和访问令牌签发。
type Service struct {
	users *users.Service
	key   []byte
}

// NewService 绑定用户服务并保存签名密钥的副本，供令牌签发和验证共用。
func NewService(accounts *users.Service, key []byte) (*Service, error) {
	if len(key) < 32 {
		return nil, errors.New("JWT 签名密钥不足 32 字节")
	}
	return &Service{users: accounts, key: slices.Clone(key)}, nil
}

// CurrentUser 根据已验证的 UUID 查询公开字段，区分账号不存在和数据库故障。
func (s *Service) CurrentUser(ctx context.Context, id pgtype.UUID) (users.PublicUser, error) {
	user, err := s.users.GetPublicUserByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return users.PublicUser{}, errUserGone
	}
	return user, err
}

// Register 先对原始密码生成哈希，再由单条 INSERT 和唯一约束裁决并发注册。
func (s *Service) Register(ctx context.Context, email, password string) (users.PublicUser, error) {
	email, err := users.NormalizeEmail(email)
	if err != nil || len(password) > 72 || utf8.RuneCountInString(password) < 8 {
		return users.PublicUser{}, errInvalidInput
	}
	if err := ctx.Err(); err != nil {
		return users.PublicUser{}, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return users.PublicUser{}, err
	}
	return s.users.Create(ctx, email, string(hash))
}

// AccessToken 是登录成功后交给客户端的短期凭据。
type AccessToken struct {
	Token     string `json:"access_token"`
	Type      string `json:"token_type"`
	ExpiresIn int64  `json:"expires_in"`
}

// Login 只读查询账号并比较原始密码；验证通过后以用户 UUID 为主体签发 HS256 令牌。
func (s *Service) Login(ctx context.Context, email, password string) (AccessToken, error) {
	email, err := users.NormalizeEmail(email)
	if err != nil {
		return AccessToken{}, errInvalidInput
	}
	if len(password) > 72 {
		return AccessToken{}, errInvalidCredentials
	}
	id, hash, err := s.users.GetLoginCredentials(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		return AccessToken{}, errInvalidCredentials
	}
	if err != nil {
		return AccessToken{}, err
	}
	if err := ctx.Err(); err != nil {
		return AccessToken{}, err
	}
	err = bcrypt.CompareHashAndPassword([]byte(hash), []byte(password))
	if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
		return AccessToken{}, errInvalidCredentials
	}
	if err != nil {
		return AccessToken{}, err
	}
	return issueToken(s.key, id, time.Now())
}
