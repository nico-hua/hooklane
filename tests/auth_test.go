//go:build integration

// Package tests 使用临时 PostgreSQL 验证完整 HTTP 请求和数据库约束。
package tests

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/auth"
	"github.com/nico-hua/hooklane/internal/health"
	"github.com/nico-hua/hooklane/internal/postgres/userdb"
	"github.com/testcontainers/testcontainers-go"
	tcpg "github.com/testcontainers/testcontainers-go/modules/postgres"
	"golang.org/x/crypto/bcrypt"
)

// post 向真实 Gin 路由发送凭据，调用方只输出状态或断言说明。
func post(router http.Handler, path, email, password string) *httptest.ResponseRecorder {
	body, err := json.Marshal(map[string]string{"email": email, "password": password})
	if err != nil {
		panic(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/auth/"+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// currentUser 通过完整的中间件和处理函数链读取用户资料，不输出认证头。
func currentUser(router http.Handler, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/v1/auth/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// checkToken 验证 HS256 签名、身份和有效期，并确认改动签名或到期会被拒绝。
func checkToken(t *testing.T, raw, id string, key []byte) {
	t.Helper()
	// 验证器只接受项目固定的算法，并复用测试服务的随机密钥。
	keyFunc := func(_ *jwt.Token) (any, error) { return key, nil }
	claims := &jwt.RegisteredClaims{}
	opts := []jwt.ParserOption{jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired(), jwt.WithIssuedAt()}
	token, err := jwt.ParseWithClaims(raw, claims, keyFunc, opts...)
	if err != nil || !token.Valid || claims.Subject != id || claims.IssuedAt == nil || claims.ExpiresAt == nil {
		t.Fatal("令牌签名、用户身份或时间声明不正确")
	}
	if claims.ExpiresAt.Sub(claims.IssuedAt.Time) != 15*time.Minute || time.Since(claims.IssuedAt.Time) > time.Minute {
		t.Fatal("令牌签发时间或有效期异常")
	}
	parts := strings.Split(raw, ".")
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(signature) == 0 {
		t.Fatal("无效的签名编码")
	}
	signature[0] ^= 1
	parts[2] = base64.RawURLEncoding.EncodeToString(signature)
	if _, err := jwt.Parse(strings.Join(parts, "."), keyFunc, opts...); !errors.Is(err, jwt.ErrTokenSignatureInvalid) {
		t.Fatal("篡改签名后应校验失败")
	}
	// 将验证时间推进到过期边界，避免真实等待十五分钟。
	atExpiry := func() time.Time { return claims.ExpiresAt.Time }
	if _, err := jwt.Parse(raw, keyFunc, append(opts, jwt.WithTimeFunc(atExpiry))...); !errors.Is(err, jwt.ErrTokenExpired) {
		t.Fatal("已过期令牌应被拒绝")
	}
}

// TestAuthFlow 在独立容器中验证注册竞争、哈希存储、登录和健康接口，结束后清理容器。
func TestAuthFlow(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	schema, err := filepath.Abs("../sql/schema/users.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := tcpg.Run(ctx, "postgres:17.12-bookworm", tcpg.WithInitScripts(schema), tcpg.BasicWaitStrategies())
	testcontainers.CleanupContainer(t, db)
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := db.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal("无法获取临时库地址")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("连接测试库失败")
	}
	defer pool.Close()
	key := make([]byte, 32)
	rand.Read(key)
	service, err := auth.NewService(userdb.New(pool), key)
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	logger := slog.New(slog.DiscardHandler)
	auth.RegisterRoutes(router, service, logger)
	health.RegisterRoutes(router, pool, logger)

	const password = " 密码原样 AbC "
	for _, bad := range []string{"", "密码太短", strings.Repeat("密", 25)} {
		if post(router, "register", "alice@example.com", bad).Code != 400 {
			t.Fatal("注册密码未按字符下限和字节上限校验")
		}
	}
	if post(router, "register", "invalid address", password).Code != 400 {
		t.Fatal("无效邮箱应被拒绝")
	}
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, email := range []string{" Alice@Example.COM ", "alice@example.com"} {
		// 两个请求等待同一启动信号，各自返回结果给主测试线程。
		go func() {
			<-start
			results <- post(router, "register", email, password)
		}()
	}
	close(start)
	var public map[string]json.RawMessage
	var statuses []int
	for range 2 {
		rec := <-results
		statuses = append(statuses, rec.Code)
		if rec.Code == 201 && json.Unmarshal(rec.Body.Bytes(), &public) != nil {
			t.Fatal("注册响应不是 JSON 对象")
		}
	}
	sort.Ints(statuses)
	if statuses[0] != 201 || statuses[1] != 409 {
		t.Fatalf("并发注册状态码 = %v", statuses)
	}
	var id, email string
	var created time.Time
	if len(public) != 3 || json.Unmarshal(public["id"], &id) != nil || json.Unmarshal(public["email"], &email) != nil ||
		json.Unmarshal(public["created_at"], &created) != nil || created.IsZero() || email != "alice@example.com" {
		t.Fatal("注册响应应仅包含公开的 UUID、规范化邮箱和创建时间")
	}
	var count int
	var storedID, hash string
	var updated, storedCreated time.Time
	err = pool.QueryRow(ctx, "SELECT count(*) OVER (), id::text, password_hash, created_at, updated_at FROM users").Scan(&count, &storedID, &hash, &storedCreated, &updated)
	if err != nil || count != 1 || storedID != id || !storedCreated.Equal(created) || hash == password || bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		t.Fatal("数据库应仅存一条记录，并保存正确的 bcrypt 哈希及数据库生成的身份和时间")
	}
	ok := post(router, "login", " ALICE@example.com ", password)
	var login auth.AccessToken
	if ok.Code != 200 || json.Unmarshal(ok.Body.Bytes(), &login) != nil || login.Type != "Bearer" || login.ExpiresIn != 900 {
		t.Fatal("登录令牌响应不正确")
	}
	checkToken(t, login.Token, id, key)
	me := currentUser(router, login.Token)
	var profile auth.PublicUser
	var fields map[string]json.RawMessage
	if me.Code != 200 || json.Unmarshal(me.Body.Bytes(), &profile) != nil ||
		json.Unmarshal(me.Body.Bytes(), &fields) != nil || len(fields) != 3 ||
		profile.ID != id || profile.Email != email || !profile.CreatedAt.Equal(created) {
		t.Fatal("当前用户接口应返回与已验证身份对应的三个公开字段")
	}
	wrong := post(router, "login", email, strings.TrimSpace(password))
	missing := post(router, "login", "absent@example.com", password)
	var failure struct{ Message string }
	if wrong.Code != 401 || missing.Code != 401 || wrong.Body.String() != missing.Body.String() ||
		json.Unmarshal(wrong.Body.Bytes(), &failure) != nil || failure.Message != "邮箱或密码错误" {
		t.Fatal("错误密码与不存在的邮箱应返回相同的 401 响应")
	}
	var after time.Time
	if err := pool.QueryRow(ctx, "SELECT updated_at FROM users WHERE id=$1", id).Scan(&after); err != nil || !after.Equal(updated) {
		t.Fatal("登录改变了更新时间")
	}
	if _, err := pool.Exec(ctx, "DELETE FROM users WHERE id=$1", id); err != nil {
		t.Fatal("清理临时用户失败")
	}
	if currentUser(router, login.Token).Code != 401 {
		t.Fatal("令牌对应用户已删除时应返回 401")
	}
	pool.Close()
	if currentUser(router, login.Token).Code != 500 {
		t.Fatal("查询当前用户遇到数据库故障应返回 500")
	}
	if post(router, "login", email, password).Code != 500 {
		t.Fatal("数据库故障应作为服务端错误处理")
	}
	for path, want := range map[string]int{"/livez": 200, "/readyz": 503} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Fatalf("%s 返回 %d，期望 %d", path, rec.Code, want)
		}
	}
}
