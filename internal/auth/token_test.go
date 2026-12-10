package auth

import (
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// TestAccessToken 验证固定算法、身份、有效期，以及签名被改变和恰好过期时的拒绝行为。
func TestAccessToken(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	id := "b01fa4db-7fba-465b-bc5b-466790bb0b13"
	now := time.Unix(1700000000, 0)
	issued, err := issueToken(key, id, now)
	if err != nil || issued.ExpiresIn != 86_400 || issued.Type != "Bearer" {
		t.Fatal("访问令牌响应不正确")
	}
	// 始终按服务端指定的算法和密钥校验，不采信令牌携带的算法选择。
	lookup := func(_ *jwt.Token) (any, error) { return key, nil }
	// 验证时钟可推进到过期边界。
	clock := func() time.Time { return now }
	options := []jwt.ParserOption{jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithTimeFunc(clock)}
	var claims jwt.RegisteredClaims
	valid, err := jwt.ParseWithClaims(issued.Token, &claims, lookup, options...)
	if err != nil || !valid.Valid || claims.Subject != id || claims.IssuedAt == nil || !claims.IssuedAt.Equal(now) ||
		claims.ExpiresAt == nil || !claims.ExpiresAt.Equal(now.Add(24*time.Hour)) {
		t.Fatal("签名或令牌声明不正确")
	}
	start := strings.LastIndexByte(issued.Token, '.') + 1
	first := "A"
	if issued.Token[start] == 'A' {
		first = "B"
	}
	altered := issued.Token[:start] + first + issued.Token[start+1:]
	if _, err := jwt.Parse(altered, lookup, options...); !errors.Is(err, jwt.ErrTokenSignatureInvalid) {
		t.Fatal("修改签名后应拒绝令牌")
	}
	now = claims.ExpiresAt.Add(-time.Second)
	if _, err := jwt.Parse(issued.Token, lookup, options...); err != nil {
		t.Fatal("到期前一秒令牌应仍然有效")
	}
	now = claims.ExpiresAt.Time
	if _, err := jwt.Parse(issued.Token, lookup, options...); !errors.Is(err, jwt.ErrTokenExpired) {
		t.Fatal("到期时应拒绝令牌")
	}
}
