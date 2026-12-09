package auth

import (
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// issueToken 以用户 UUID 签发 HS256 访问令牌，同一时刻用于计算签发时间和过期时间。
func issueToken(key []byte, id string, now time.Time) (AccessToken, error) {
	claims := jwt.RegisteredClaims{
		Subject:   id,
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(tokenLifetime)),
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(key)
	if err != nil {
		return AccessToken{}, err
	}
	return AccessToken{Token: signed, Type: "Bearer", ExpiresIn: int64(tokenLifetime / time.Second)}, nil
}
