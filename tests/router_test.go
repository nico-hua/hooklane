//go:build integration

package tests

import (
	"crypto/rand"
	"encoding/base64"
	"log/slog"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/api"
	"github.com/nico-hua/hooklane/internal/api_keys"
	"github.com/nico-hua/hooklane/internal/auth"
	"github.com/nico-hua/hooklane/internal/circuitbreaker"
	"github.com/nico-hua/hooklane/internal/endpoint_secrets"
	"github.com/nico-hua/hooklane/internal/endpoints"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/events"
	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/organisation_invites"
	"github.com/nico-hua/hooklane/internal/organisation_members"
	"github.com/nico-hua/hooklane/internal/organisations"
	"github.com/nico-hua/hooklane/internal/projects"
	"github.com/nico-hua/hooklane/internal/subscriptions"
	"github.com/nico-hua/hooklane/internal/users"
)

// testSecrets 为每个隔离环境生成临时主密钥，仅由该环境的 API 和执行器共享。
func testSecrets(t *testing.T) *endpointsecrets.Service {
	t.Helper()
	key := make([]byte, 32)
	rand.Read(key)
	s, err := endpointsecrets.NewService(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// newTestRouter 用测试数据库和签名密钥装配生产路由，确保测试经过实际的鉴权分组。
func newTestRouter(t *testing.T, pool *pgxpool.Pool, key []byte, secrets *endpointsecrets.Service) http.Handler {
	t.Helper()
	return routerWithBreaker(t, pool, key, secrets, circuitbreaker.Reader{})
}

// routerWithBreaker 只在熔断集成测试中注入对应隔离 Redis 的只读客户端。
func routerWithBreaker(t *testing.T, pool *pgxpool.Pool, key []byte, secrets *endpointsecrets.Service, reader circuitbreaker.Reader) http.Handler {
	t.Helper()
	accounts, err := auth.NewService(users.NewService(pool), key)
	if err != nil {
		t.Fatal(err)
	}
	telemetry := metrics.NewAPI()
	return api.NewRouter(api.Dependencies{
		Pool: pool, Logger: slog.New(slog.DiscardHandler), Auth: accounts,
		Metrics:       telemetry,
		Organisations: organisations.NewService(pool),
		Members:       organisationmembers.NewService(pool),
		Invites:       organisationinvites.NewService(pool),
		Projects:      projects.NewService(pool),
		Endpoints:     endpoints.NewService(pool, secrets, reader),
		Subscriptions: subscriptions.NewService(pool),
		APIKeys:       apikeys.NewService(pool),
		Events:        events.NewService(pool, telemetry),
		Deliveries:    eventdeliveries.NewService(pool),
	})
}
