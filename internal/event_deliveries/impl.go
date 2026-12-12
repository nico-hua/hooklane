// Package eventdeliveries 创建事件匹配产生的投递记录，并向组织成员提供查询。
package eventdeliveries

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nico-hua/hooklane/internal/event_deliveries/repo"
)

var (
	errInput    = errors.New("资源标识或分页参数无效")
	errNotFound = errors.New("请求的资源不存在")
)

// Target 保存匹配订阅时取得的端点、订阅和目标地址快照。
type Target struct {
	EndpointID     pgtype.UUID
	SubscriptionID pgtype.UUID
	TargetURL      string
}

// CreateBatch 在事件事务中分批写入投递，全部成功后返回数据库生成的 ID，失败由调用方回滚。
func CreateBatch(ctx context.Context, tx pgx.Tx, eventID pgtype.UUID, targets []Target) ([]pgtype.UUID, error) {
	const batchSize = 500
	q := repo.New(tx)
	deliveryIDs := make([]pgtype.UUID, 0, len(targets))
	for batch := range slices.Chunk(targets, batchSize) {
		params := repo.CreateDeliveriesParams{
			EventID:         eventID,
			EndpointIds:     make([]pgtype.UUID, len(batch)),
			SubscriptionIds: make([]pgtype.UUID, len(batch)),
			TargetUrls:      make([]string, len(batch)),
		}
		// PostgreSQL 按下标并排展开三个数组，同一位置始终来自同一条匹配记录。
		for i, target := range batch {
			params.EndpointIds[i] = target.EndpointID
			params.SubscriptionIds[i] = target.SubscriptionID
			params.TargetUrls[i] = target.TargetURL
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

// Service 使用进程共享的连接池查询投递记录。
type Service struct {
	pool *pgxpool.Pool
}

// NewService 创建投递查询服务，连接池由调用方关闭。
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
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

// get 一次查询校验成员身份、事件与端点的项目归属，并返回指定投递记录。
func (s *Service) get(ctx context.Context, sc scope, deliveryID pgtype.UUID) (Delivery, error) {
	row, err := repo.New(s.pool).GetVisibleDelivery(ctx, repo.GetVisibleDeliveryParams{
		OrganisationID: sc.orgID, UserID: sc.userID, ProjectID: sc.projectID, DeliveryID: deliveryID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Delivery{}, errNotFound
	}
	if err != nil {
		return Delivery{}, err
	}
	return publicDelivery(row.EventDelivery, row.EndpointName), nil
}
