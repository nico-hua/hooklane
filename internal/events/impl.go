// Package events 在项目内幂等接收事件，并在同一事务内匹配订阅、生成投递记录和 Outbox 任务。
package events

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/common/eventtype"
	"github.com/nico-hua/hooklane/internal/event_deliveries"
	"github.com/nico-hua/hooklane/internal/events/repo"
	"github.com/nico-hua/hooklane/internal/metrics"
	"github.com/nico-hua/hooklane/internal/outbox"
	projectrepo "github.com/nico-hua/hooklane/internal/projects/repo"
	subscriptionrepo "github.com/nico-hua/hooklane/internal/subscriptions/repo"
	"github.com/nico-hua/hooklane/internal/tracing"
)

var (
	errInput     = errors.New("事件类型、数据、幂等键、资源标识或分页参数无效")
	errNotFound  = errors.New("请求的资源不存在")
	errForbidden = errors.New("只有组织创建者可以创建事件")
	errConflict  = errors.New("该幂等键已用于不同的事件内容")
)

// Service 负责项目内事件的接入、路由与读取。
type Service struct {
	pool    *pgxpool.Pool
	metrics *metrics.API
}

// NewService 复用进程持有的连接池和 API 指标，连接池由进程关闭。
func NewService(pool *pgxpool.Pool, telemetry *metrics.API) *Service {
	return &Service{pool: pool, metrics: telemetry}
}

// Summary 是创建、幂等重放和列表共用的路由摘要。
type Summary struct {
	ID           string     `json:"id"`
	ProjectID    string     `json:"project_id"`
	EventType    string     `json:"event_type"`
	MatchedCount int32      `json:"matched_count"`
	CreatedAt    time.Time  `json:"created_at"`
	RoutedAt     *time.Time `json:"routed_at"`
}

// Detail 仅在详情中提供幂等键和原始 JSON 数据，不暴露请求摘要。
type Detail struct {
	Summary
	IdempotencyKey string         `json:"idempotency_key"`
	Data           jsontext.Value `json:"data"`
}

type createInput struct {
	EventType string         `json:"event_type"`
	Data      jsontext.Value `json:"data"`
}

type scope struct {
	userID, orgID, projectID pgtype.UUID
}

// eventWriter 将项目身份和对应的事务内授权绑定，两个入口都必须执行复核。
type eventWriter interface {
	ProjectID() pgtype.UUID
	AuthorizeEvent(context.Context, pgx.Tx) error
}

// ProjectID 返回后台请求路径中已经通过成员资格预检的项目。
func (sc scope) ProjectID() pgtype.UUID {
	return sc.projectID
}

// AuthorizeEvent 在事件事务中复核并锁定组织创建者的成员关系。
func (sc scope) AuthorizeEvent(ctx context.Context, tx pgx.Tx) error {
	return checkOwner(ctx, tx, sc)
}

// summary 将查询返回的公开列转换为事件摘要，保留可空的路由完成时间。
func summary(id, projectID pgtype.UUID, eventType string, count int32, created, routed pgtype.Timestamptz) Summary {
	item := Summary{
		ID: id.String(), ProjectID: projectID.String(), EventType: eventType,
		MatchedCount: count, CreatedAt: created.Time,
	}
	if routed.Valid {
		item.RoutedAt = &routed.Time
	}
	return item
}

// prepare 在开启事务前校验输入，按对象键排序并保留数组顺序和 JSON 数字原文。
func prepare(projectID pgtype.UUID, key string, body createInput) (repo.InsertEventParams, error) {
	key = strings.TrimSpace(key)
	eventType, valid := eventtype.Normalize(body.EventType)
	if !valid || body.Data.Kind() != '{' || key == "" || !utf8.ValidString(key) ||
		utf8.RuneCountInString(key) > 255 || strings.ContainsRune(key, 0) {
		return repo.InsertEventParams{}, errInput
	}
	if err := body.Data.Format(jsontext.ReorderRawObjects(true)); err != nil {
		return repo.InsertEventParams{}, errInput
	}
	// 类型中禁止 NUL，分隔符将类型和数据的边界固定下来。
	hash := sha256.New()
	hash.Write([]byte(eventType))
	hash.Write([]byte{0})
	hash.Write(body.Data)
	return repo.InsertEventParams{
		ProjectID: projectID, EventType: eventType, Data: body.Data,
		IdempotencyKey: key, RequestHash: hex.EncodeToString(hash.Sum(nil)),
	}, nil
}

// checkOwner 同时校验项目归属和角色。预检的共享锁随语句释放，写入时持有到事务结束。
func checkOwner(ctx context.Context, db repo.DBTX, sc scope) error {
	role, err := repo.New(db).LockEventProjectRole(ctx, repo.LockEventProjectRoleParams{
		OrganisationID: sc.orgID, UserID: sc.userID, ProjectID: sc.projectID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return errNotFound
	}
	if err != nil {
		return err
	}
	if role != "owner" {
		return errForbidden
	}
	return nil
}

// create 在同一事务内锁定授权依据、幂等写入事件，并仅对新事件执行路由。
func (s *Service) create(ctx context.Context, writer eventWriter, key string, body createInput) (Summary, bool, error) {
	ctx, span := tracing.Start(ctx, "event.create")
	defer span.End()
	input, err := prepare(writer.ProjectID(), key, body)
	if err != nil {
		tracing.Fail(span, "invalid_input")
		return Summary{}, false, err
	}
	var item Summary
	var created bool
	// 读已提交允许冲突后的下一条 SELECT 看到刚刚提交的并发请求。
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := writer.AuthorizeEvent(ctx, tx); err != nil {
			return err
		}
		q := repo.New(tx)
		checkCtx, check := tracing.Start(ctx, "event.idempotency")
		id, err := q.InsertEvent(checkCtx, input)
		if errors.Is(err, pgx.ErrNoRows) {
			item, err = replay(checkCtx, q, input)
			if err != nil {
				tracing.Fail(check, "replay_failed")
			}
			check.End()
			return err
		}
		if err != nil {
			tracing.Fail(check, "insert_failed")
		}
		check.End()
		if err != nil {
			// JSONB 不支持 NUL、超出 numeric 范围的数字或过深的嵌套。
			var dbErr *pgconn.PgError
			if errors.As(err, &dbErr) {
				switch dbErr.Code {
				case "22P05", "22003", "22P02", "54001":
					return errInput
				}
			}
			return err
		}
		created = true
		item, err = route(ctx, tx, id, input)
		return err
	})
	if err != nil {
		tracing.Fail(span, "event_not_committed")
		return Summary{}, false, err
	}
	span.SetAttributes(attribute.String("event_id", item.ID), attribute.Bool("duplicate", !created), attribute.Int64("matched_count", int64(item.MatchedCount)))
	s.metrics.RecordEvent(created)
	return item, created, nil
}

// replay 只读取同项目下历史事件的摘要，订阅变化不会触发重新匹配。
func replay(ctx context.Context, q *repo.Queries, input repo.InsertEventParams) (Summary, error) {
	row, err := q.GetEventByKey(ctx, repo.GetEventByKeyParams{
		ProjectID: input.ProjectID, IdempotencyKey: input.IdempotencyKey,
	})
	if err != nil {
		return Summary{}, err
	}
	if row.RequestHash != input.RequestHash {
		return Summary{}, errConflict
	}
	return summary(row.ID, row.ProjectID, row.EventType, row.MatchedCount, row.CreatedAt, row.RoutedAt), nil
}

// route 在同一事务内写入投递快照及对应的首代 Outbox 任务，零匹配也要回填路由时间。
func route(ctx context.Context, tx pgx.Tx, id pgtype.UUID, input repo.InsertEventParams) (Summary, error) {
	matchCtx, matchSpan := tracing.Start(ctx, "subscription.match")
	matches, err := subscriptionrepo.New(tx).MatchSubscriptions(matchCtx, subscriptionrepo.MatchSubscriptionsParams{
		ProjectID: input.ProjectID, EventType: input.EventType,
	})
	if err != nil {
		tracing.Fail(matchSpan, "match_failed")
	}
	matchSpan.End()
	if err != nil {
		return Summary{}, err
	}
	targets := make([]eventdeliveries.Target, len(matches))
	for i, match := range matches {
		targets[i] = eventdeliveries.Target{
			EndpointID: match.EndpointID, SubscriptionID: match.SubscriptionID, TargetURL: match.TargetUrl, SigningSecretID: match.SigningSecretID,
		}
	}
	deliveryCtx, deliverySpan := tracing.Start(ctx, "delivery.create")
	deliveryIDs, err := eventdeliveries.CreateBatch(deliveryCtx, tx, id, targets)
	if err != nil {
		tracing.Fail(deliverySpan, "delivery_insert_failed")
	}
	deliverySpan.End()
	if err != nil {
		return Summary{}, err
	}
	// 同批任务保存同一父 Span，后续发布和消费各自续接。
	outboxCtx, outboxSpan := tracing.Start(ctx, "outbox.create")
	outboxSpan.SetAttributes(attribute.String("event_id", id.String()), attribute.Int("delivery_count", len(deliveryIDs)))
	err = outbox.CreateBatch(outboxCtx, tx, deliveryIDs)
	if err != nil {
		tracing.Fail(outboxSpan, "outbox_insert_failed")
	}
	outboxSpan.End()
	if err != nil {
		return Summary{}, err
	}
	row, err := repo.New(tx).CompleteRouting(ctx, repo.CompleteRoutingParams{
		ID: id, ProjectID: input.ProjectID, MatchedCount: int32(len(matches)),
	})
	if err != nil {
		return Summary{}, err
	}
	return summary(row.ID, row.ProjectID, row.EventType, row.MatchedCount, row.CreatedAt, row.RoutedAt), nil
}

// list 在同一只读快照中校验项目可见性，按相同事件类型筛选条件读取摘要分页与总数。
func (s *Service) list(ctx context.Context, sc scope, filter pgtype.Text, limit int32, offset int64) ([]Summary, int64, error) {
	var rows []repo.ListEventsRow
	var total int64
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	// 可见性校验与分页共用快照，防止成员变动导致空列表与无权限混淆。
	err := pgx.BeginTxFunc(ctx, s.pool, options, func(tx pgx.Tx) error {
		_, err := projectrepo.New(tx).GetVisibleProject(ctx, projectrepo.GetVisibleProjectParams{
			OrganisationID: sc.orgID, UserID: sc.userID, ID: sc.projectID,
		})
		if err != nil {
			return err
		}
		q := repo.New(tx)
		total, err = q.CountEvents(ctx, repo.CountEventsParams{ProjectID: sc.projectID, EventType: filter})
		if err != nil || offset >= total {
			return err
		}
		rows, err = q.ListEvents(ctx, repo.ListEventsParams{
			ProjectID: sc.projectID, EventType: filter, PageLimit: limit, PageOffset: offset,
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, errNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	items := make([]Summary, 0, len(rows))
	for _, row := range rows {
		items = append(items, summary(row.ID, row.ProjectID, row.EventType, row.MatchedCount, row.CreatedAt, row.RoutedAt))
	}
	return items, total, nil
}

// get 按组织、项目、事件和当前成员查询详情，直接传递 JSONB 避免浮点转换。
func (s *Service) get(ctx context.Context, sc scope, id pgtype.UUID) (Detail, error) {
	row, err := repo.New(s.pool).GetVisibleEvent(ctx, repo.GetVisibleEventParams{
		OrganisationID: sc.orgID, UserID: sc.userID, ProjectID: sc.projectID, ID: id,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Detail{}, errNotFound
	}
	if err != nil {
		return Detail{}, err
	}
	return Detail{
		Summary:        summary(row.ID, row.ProjectID, row.EventType, row.MatchedCount, row.CreatedAt, row.RoutedAt),
		IdempotencyKey: row.IdempotencyKey, Data: row.Data,
	}, nil
}
