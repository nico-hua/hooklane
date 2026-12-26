// Package eventdeliveries 创建和查询投递记录，并为消费者原子分配执行租约。
package eventdeliveries

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/delivery_attempts"
	"github.com/nico-hua/hooklane/internal/event_deliveries/repo"
	"github.com/nico-hua/hooklane/internal/metrics"
	projectrepo "github.com/nico-hua/hooklane/internal/projects/repo"
)

var (
	errInput    = errors.New("资源标识、筛选条件、分页参数或重放代次无效")
	errNotFound = errors.New("请求的资源不存在")
)

// Target 保存匹配订阅时取得的端点、订阅、签名密钥引用和目标地址快照。
type Target struct {
	SigningSecretID pgtype.UUID
	EndpointID      pgtype.UUID
	SubscriptionID  pgtype.UUID
	TargetURL       string
}

// CreateBatch 在事件事务中分批写入投递，全部成功后返回数据库生成的 ID，失败由调用方回滚。
func CreateBatch(ctx context.Context, tx pgx.Tx, eventID pgtype.UUID, targets []Target) ([]pgtype.UUID, error) {
	const batchSize = 500
	q := repo.New(tx)
	deliveryIDs := make([]pgtype.UUID, 0, len(targets))
	for batch := range slices.Chunk(targets, batchSize) {
		params := repo.CreateDeliveriesParams{
			EventID:          eventID,
			EndpointIds:      make([]pgtype.UUID, len(batch)),
			SubscriptionIds:  make([]pgtype.UUID, len(batch)),
			TargetUrls:       make([]string, len(batch)),
			SigningSecretIds: make([]pgtype.UUID, len(batch)),
		}
		// PostgreSQL 按下标并排展开四个数组，同一位置始终来自同一条匹配记录。
		for i, target := range batch {
			params.EndpointIds[i] = target.EndpointID
			params.SubscriptionIds[i] = target.SubscriptionID
			params.TargetUrls[i] = target.TargetURL
			params.SigningSecretIds[i] = target.SigningSecretID
		}
		ids, err := q.CreateDeliveries(ctx, params)
		if err != nil {
			return nil, fmt.Errorf("批量创建投递记录: %w", err)
		}
		if len(ids) != len(batch) {
			return nil, fmt.Errorf("应创建 %d 条投递记录，实际创建 %d 条", len(batch), len(ids))
		}
		deliveryIDs = append(deliveryIDs, ids...)
	}
	return deliveryIDs, nil
}

// Service 使用进程共享的连接池查询和领取投递记录。
type Service struct {
	pool    *pgxpool.Pool
	retry   RetryPolicy
	logger  *slog.Logger
	metrics *metrics.Worker
}

// WithMetrics 为 Worker 绑定进程级采集器，保留原服务及其连接池的所有权。
func (s Service) WithMetrics(m *metrics.Worker) *Service {
	s.metrics = m
	return &s
}

// NewService 创建投递服务，连接池由调用方关闭。
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool, retry: DefaultRetryPolicy(), logger: slog.Default()}
}

// NewServiceWithRetry 为消费者注入经过校验的重试策略与进程日志，连接池由调用方持有。
func NewServiceWithRetry(pool *pgxpool.Pool, policy RetryPolicy, logger *slog.Logger) (*Service, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	if pool == nil || logger == nil {
		return nil, errors.New("投递重试缺少数据库连接池或日志记录器")
	}
	return &Service{pool: pool, retry: policy, logger: logger}, nil
}

// Lease 是已提交的投递执行权。令牌仅用于当前代次的执行回写，与 Relay 的发布令牌无关。
type Lease struct {
	Delivery                  Delivery
	TraceParent, TraceState   string
	OrganisationID            string
	MaxConcurrency            int32
	RateLimit, RateLimitBurst int32
	CircuitBreakerEnabled     bool
	Generation                int32
	LockToken                 pgtype.UUID
	LockedUntil               time.Time
}

// ClaimResult 区分领取、幂等结束、非法消息和暂时无法执行的任务。数据库故障单独返回错误。
type ClaimResult string

const (
	// Claimed 表示已取得执行权。
	Claimed ClaimResult = "claimed"
	// Duplicate 表示投递已有执行者或已经结束。
	Duplicate ClaimResult = "duplicate"
	// Stale 表示消息属于旧代次。
	Stale ClaimResult = "stale"
	// Closed 表示当前调度已关闭。
	Closed ClaimResult = "closed"
	// Future 表示消息代次超前于数据库记录。
	Future ClaimResult = "future"
	// Invalid 表示标识、关联关系或调度代次不合法。
	Invalid ClaimResult = "invalid"
	// NotReady 表示投递或发布状态尚不允许执行。
	NotReady ClaimResult = "not_ready"
	// RecoveryRequired 表示执行租约已失效，须由恢复流程接管。
	RecoveryRequired ClaimResult = "recovery_required"
)

// Claim 在短事务内锁定投递及对应的 Outbox，复核调度状态并分配执行租约。仅在提交成功后交出令牌。
func (s *Service) Claim(ctx context.Context, outboxID, deliveryID pgtype.UUID, generation int32, lease time.Duration) (Lease, ClaimResult, error) {
	if !outboxID.Valid || !deliveryID.Valid || generation < 1 {
		return Lease{}, Invalid, nil
	}
	if lease < time.Microsecond {
		return Lease{}, "", errors.New("执行租约必须至少为一微秒")
	}
	var granted Lease
	var result ClaimResult
	// 两次查询共享行锁，避免判断完成后被其他消费者或 Relay 改写。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := repo.New(tx)
		state, err := q.LockDelivery(ctx, repo.LockDeliveryParams{DeliveryID: deliveryID, OutboxID: outboxID})
		if errors.Is(err, pgx.ErrNoRows) {
			result = Invalid
			return nil
		}
		if err != nil {
			return err
		}
		result = classifyDelivery(state, generation)
		if result != Claimed {
			return nil
		}
		row, err := q.ClaimDelivery(ctx, repo.ClaimDeliveryParams{
			DeliveryID: deliveryID, OutboxID: outboxID, Generation: generation,
			LeaseDuration: pgtype.Interval{Microseconds: lease.Microseconds(), Valid: true},
		})
		if err != nil {
			return err
		}
		granted = Lease{
			Delivery: publicDelivery(row, state.EndpointName), Generation: row.Generation,
			TraceParent: state.TraceParent, TraceState: state.TraceState,
			OrganisationID: state.OrganisationID.String(), MaxConcurrency: state.MaxConcurrency,
			RateLimit: state.RateLimit, RateLimitBurst: state.RateLimitBurst,
			CircuitBreakerEnabled: state.CircuitBreakerEnabled,
			LockToken:             row.LockToken, LockedUntil: row.LockedUntil.Time,
		}
		return nil
	})
	if err != nil {
		return Lease{}, "", fmt.Errorf("领取投递: %w", err)
	}
	return granted, result, nil
}

// classifyDelivery 按锁定的数据库状态判断是否允许领取，只有当前代次的待投递记录能进入条件更新。
func classifyDelivery(state repo.LockDeliveryRow, generation int32) ClaimResult {
	switch {
	case generation < state.Generation:
		return Stale
	case generation > state.Generation:
		return Future
	case generation != state.OutboxGeneration:
		return Invalid
	case state.OutboxStatus == "closed":
		return Closed
	case state.Status == "succeeded" || state.Status == "dead_letter" || state.LeaseActive:
		return Duplicate
	case state.Status == "processing":
		return RecoveryRequired
	case state.Status == "pending" && (state.OutboxStatus == "leased" || state.OutboxStatus == "published"):
		return Claimed
	default:
		return NotReady
	}
}

// Delivery 向成员展示当前端点名称和匹配时保存的目标地址。
type Delivery struct {
	ID             string    `json:"id"`
	EventID        string    `json:"event_id"`
	EndpointID     string    `json:"endpoint_id"`
	EndpointName   string    `json:"endpoint_name"`
	SubscriptionID string    `json:"subscription_id"`
	TargetURL      string    `json:"target_url"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// publicDelivery 将数据库投递行和关联端点的名称转换为接口响应。
func publicDelivery(row repo.EventDelivery, endpointName string) Delivery {
	return Delivery{
		ID: row.ID.String(), EventID: row.EventID.String(),
		EndpointID: row.EndpointID.String(), EndpointName: endpointName,
		SubscriptionID: row.SubscriptionID.String(), TargetURL: row.TargetUrl, Status: row.Status,
		CreatedAt: row.CreatedAt.Time, UpdatedAt: row.UpdatedAt.Time,
	}
}

type scope struct {
	userID, orgID, projectID pgtype.UUID
}

// list 在同一只读快照中确认事件可见，并读取与项目和订阅归属一致的投递分页与总数。
func (s *Service) list(ctx context.Context, sc scope, eventID pgtype.UUID, limit int32, offset int64) ([]Delivery, int64, error) {
	var rows []repo.ListDeliveriesRow
	var total int64
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	// 先校验成员身份和事件归属，区分无匹配投递与事件不可见。
	err := pgx.BeginTxFunc(ctx, s.pool, options, func(tx pgx.Tx) error {
		q := repo.New(tx)
		_, err := q.GetVisibleEventID(ctx, repo.GetVisibleEventIDParams{
			OrganisationID: sc.orgID, UserID: sc.userID, ProjectID: sc.projectID, EventID: eventID,
		})
		if err != nil {
			return err
		}
		total, err = q.CountDeliveries(ctx, repo.CountDeliveriesParams{EventID: eventID, ProjectID: sc.projectID})
		if err != nil || offset >= total {
			return err
		}
		rows, err = q.ListDeliveries(ctx, repo.ListDeliveriesParams{
			EventID: eventID, ProjectID: sc.projectID, PageLimit: limit, PageOffset: offset,
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, errNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	items := make([]Delivery, 0, len(rows))
	for _, row := range rows {
		items = append(items, publicDelivery(row.EventDelivery, row.EndpointName))
	}
	return items, total, nil
}

// visibleDelivery 在调用方的查询快照内校验成员身份、事件、端点与订阅归属。
func visibleDelivery(ctx context.Context, db repo.DBTX, sc scope, deliveryID pgtype.UUID) (deliveryDetail, error) {
	row, err := repo.New(db).GetVisibleDelivery(ctx, repo.GetVisibleDeliveryParams{
		OrganisationID: sc.orgID, UserID: sc.userID, ProjectID: sc.projectID, DeliveryID: deliveryID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return deliveryDetail{}, errNotFound
	}
	if err != nil {
		return deliveryDetail{}, err
	}
	return detailOf(row.EventDelivery, row.EndpointName, row.EventType), nil
}

// deliveryDetail 为项目列表和详情增加调度信息，保留事件内列表的原有字段。
type deliveryDetail struct {
	Delivery
	EventType   string     `json:"event_type"`
	Generation  int32      `json:"generation"`
	RetryCount  int32      `json:"retry_count"`
	NextRetryAt *time.Time `json:"next_retry_at"`
}

// detailOf 只映射对成员公开的投递信息，排期之外的重试时间为空。
func detailOf(row repo.EventDelivery, name, eventType string) deliveryDetail {
	item := deliveryDetail{
		Delivery: publicDelivery(row, name), EventType: eventType, Generation: row.Generation, RetryCount: row.RetryCount,
	}
	if row.NextRetryAt.Valid {
		item.NextRetryAt = &row.NextRetryAt.Time
	}
	return item
}

type filters struct {
	status, eventType pgtype.Text
	endpointID        pgtype.UUID
}

// listProject 在同一快照内确认项目可见并读取满足全部条件的总数和当前页。
func (s *Service) listProject(ctx context.Context, sc scope, f filters, limit int32, offset int64) ([]deliveryDetail, int64, error) {
	var total int64
	var rows []repo.ListProjectDeliveriesRow
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	// 空项目仍需校验成员资格，防止通过总数推断其他组织的数据。
	err := pgx.BeginTxFunc(ctx, s.pool, options, func(tx pgx.Tx) error {
		_, err := projectrepo.New(tx).GetVisibleProject(ctx, projectrepo.GetVisibleProjectParams{
			OrganisationID: sc.orgID, ID: sc.projectID, UserID: sc.userID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		q := repo.New(tx)
		total, err = q.CountProjectDeliveries(ctx, repo.CountProjectDeliveriesParams{
			ProjectID: sc.projectID, Status: f.status, EndpointID: f.endpointID, EventType: f.eventType,
		})
		if err != nil || offset >= total {
			return err
		}
		rows, err = q.ListProjectDeliveries(ctx, repo.ListProjectDeliveriesParams{
			ProjectID: sc.projectID, Status: f.status, EndpointID: f.endpointID, EventType: f.eventType,
			PageLimit: limit, PageOffset: offset,
		})
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	items := make([]deliveryDetail, 0, len(rows))
	for _, row := range rows {
		items = append(items, detailOf(row.EventDelivery, row.EndpointName, row.EventType))
	}
	return items, total, nil
}

// attempts 将投递的可见性校验和各代尝试分页放在同一只读快照内。
func (s *Service) attempts(ctx context.Context, sc scope, id pgtype.UUID, limit int32, offset int64) ([]deliveryattempts.Attempt, int64, error) {
	var items []deliveryattempts.Attempt
	var total int64
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	// 只有可见投递才能访问尝试记录，未开始执行的投递正常返回空页。
	err := pgx.BeginTxFunc(ctx, s.pool, options, func(tx pgx.Tx) error {
		_, err := visibleDelivery(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		items, total, err = deliveryattempts.List(ctx, tx, id, limit, offset)
		return err
	})
	return items, total, err
}
