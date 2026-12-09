package auth

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// TestRequireAccessToken 验证 Bearer 中间件只放行具有有效签名、期限和用户 UUID 的 HS256 令牌。
func TestRequireAccessToken(t *testing.T) {
	key, other := make([]byte, 32), make([]byte, 32)
	rand.Read(key)
	rand.Read(other)
	const subject = "8192fa4e-d678-4477-b13a-3dd57eca22c4"
	future := jwt.NewNumericDate(time.Now().Add(time.Hour))
	past := jwt.NewNumericDate(time.Now().Add(-time.Hour))
	// 仅为本次测试签发不同声明的令牌，断言不输出令牌正文。
	sign := func(method jwt.SigningMethod, sub string, exp *jwt.NumericDate, secret []byte) string {
		token, err := jwt.NewWithClaims(method, jwt.RegisteredClaims{Subject: sub, ExpiresAt: exp}).SignedString(secret)
		if err != nil {
			t.Fatal("构造测试令牌失败")
		}
		return "Bearer " + token
	}
	router := gin.New()
	// 受保护的处理函数读取中间件验证过的身份。
	router.GET("/v1/auth/me", RequireAccessToken(key), func(c *gin.Context) {
		id := c.MustGet(userIDKey).(pgtype.UUID)
		c.String(http.StatusOK, id.String())
	})
	for _, tc := range []struct{ name, header, code string }{
		{"有效", sign(jwt.SigningMethodHS256, subject, future, key), ""},
		{"过期", sign(jwt.SigningMethodHS256, subject, past, key), "token_expired"},
		{"错误签名", sign(jwt.SigningMethodHS256, subject, future, other), "invalid_token"},
		{"错误签名且过期", sign(jwt.SigningMethodHS256, subject, past, other), "invalid_token"},
		{"缺失", "", "invalid_token"},
		{"缺失期限", sign(jwt.SigningMethodHS256, subject, nil, key), "invalid_token"},
		{"无效身份", sign(jwt.SigningMethodHS256, "not-a-uuid", future, key), "invalid_token"},
		{"其他算法", sign(jwt.SigningMethodHS384, subject, future, key), "invalid_token"},
	} {
		// 每个用例均经过真实 Gin 中间件链。
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/auth/me", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if tc.code == "" {
				if rec.Code != 200 || rec.Body.String() != subject {
					t.Fatal("有效令牌未传递用户身份")
				}
				return
			}
			var body struct{ Code string }
			if rec.Code != 401 || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Code != tc.code {
				t.Fatalf("期望 401 和 %s，收到 %d 和 %q", tc.code, rec.Code, body.Code)
			}
		})
	}
}
