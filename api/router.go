// Package api 组装 Hooklane 的 HTTP 路由树。
package api

import (
	"log/slog"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/api_keys"
	"github.com/nico-hua/hooklane/internal/auth"
	"github.com/nico-hua/hooklane/internal/common/httpapi"
	"github.com/nico-hua/hooklane/internal/endpoints"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/events"
	"github.com/nico-hua/hooklane/internal/health"
	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/organisation_invites"
	"github.com/nico-hua/hooklane/internal/organisation_members"
	"github.com/nico-hua/hooklane/internal/organisations"
	"github.com/nico-hua/hooklane/internal/projects"
	"github.com/nico-hua/hooklane/internal/subscriptions"
	"github.com/nico-hua/hooklane/internal/tracing"
)

// Dependencies 包含进程已初始化的服务，以及就绪探针使用的连接池。
type Dependencies struct {
	Pool          *pgxpool.Pool
	Logger        *slog.Logger
	Metrics       *metrics.API
	Auth          *auth.Service
	APIKeys       *apikeys.Service
	Organisations *organisations.Service
	Members       *organisationmembers.Service
	Invites       *organisationinvites.Service
	Projects      *projects.Service
	Endpoints     *endpoints.Service
	Subscriptions *subscriptions.Service
	Events        *events.Service
	Deliveries    *eventdeliveries.Service
}

// NewRouter 分离公开、后台 JWT 和外部项目密钥路由，外部鉴权与事件处理共用请求期限。
func NewRouter(d Dependencies) *gin.Engine {
	engine := gin.New()
	engine.Use(d.Metrics.Middleware, tracing.Middleware)
	engine.GET("/metrics", gin.WrapH(d.Metrics.Handler()))
	health.RegisterRoutes(engine, d.Pool, d.Logger)
	v1 := engine.Group("/v1")
	protected := v1.Group("", d.Auth.RequireAccessToken())
	external := v1.Group("", httpapi.WithTimeout, d.APIKeys.RequireAPIKey(d.Logger))
	auth.RegisterRoutes(v1, protected, d.Auth, d.Logger)
	organisations.RegisterRoutes(protected, d.Organisations, d.Logger)
	organisationmembers.RegisterRoutes(protected, d.Members, d.Logger)
	organisationinvites.RegisterRoutes(protected, d.Invites, d.Logger)
	projects.RegisterRoutes(protected, d.Projects, d.Logger)
	endpoints.RegisterRoutes(protected, d.Endpoints, d.Logger)
	subscriptions.RegisterRoutes(protected, d.Subscriptions, d.Logger)
	apikeys.RegisterRoutes(protected, d.APIKeys, d.Logger)
	events.RegisterRoutes(protected, external, d.Events, d.Logger)
	eventdeliveries.RegisterRoutes(protected, d.Deliveries, d.Logger)
	return engine
}
