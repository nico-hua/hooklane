// Package api 组装 Hooklane 的 HTTP 路由树。
package api

import (
	"log/slog"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/auth"
	"github.com/nico-hua/hooklane/internal/endpoints"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/events"
	"github.com/nico-hua/hooklane/internal/health"
	"github.com/nico-hua/hooklane/internal/organisation_invites"
	"github.com/nico-hua/hooklane/internal/organisation_members"
	"github.com/nico-hua/hooklane/internal/organisations"
	"github.com/nico-hua/hooklane/internal/projects"
	"github.com/nico-hua/hooklane/internal/subscriptions"
)

// Dependencies 包含进程已初始化的服务，以及就绪探针使用的连接池。
type Dependencies struct {
	Pool          *pgxpool.Pool
	Logger        *slog.Logger
	Auth          *auth.Service
	Organisations *organisations.Service
	Members       *organisationmembers.Service
	Invites       *organisationinvites.Service
	Projects      *projects.Service
	Endpoints     *endpoints.Service
	Subscriptions *subscriptions.Service
	Events        *events.Service
	Deliveries    *eventdeliveries.Service
}

// NewRouter 创建 Gin Engine，在统一的版本前缀下分别挂载公开和需要 JWT 的接口。
func NewRouter(d Dependencies) *gin.Engine {
	engine := gin.New()
	health.RegisterRoutes(engine, d.Pool, d.Logger)
	v1 := engine.Group("/v1")
	protected := v1.Group("", d.Auth.RequireAccessToken())
	auth.RegisterRoutes(v1, protected, d.Auth, d.Logger)
	organisations.RegisterRoutes(protected, d.Organisations, d.Logger)
	organisationmembers.RegisterRoutes(protected, d.Members, d.Logger)
	organisationinvites.RegisterRoutes(protected, d.Invites, d.Logger)
	projects.RegisterRoutes(protected, d.Projects, d.Logger)
	endpoints.RegisterRoutes(protected, d.Endpoints, d.Logger)
	subscriptions.RegisterRoutes(protected, d.Subscriptions, d.Logger)
	events.RegisterRoutes(protected, d.Events, d.Logger)
	eventdeliveries.RegisterRoutes(protected, d.Deliveries, d.Logger)
	return engine
}
