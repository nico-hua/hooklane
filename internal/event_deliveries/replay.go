package eventdeliveries

import (
	"context"
	"errors"
	"math"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/event_deliveries/repo"
	outboxrepo "github.com/nico-hua/hooklane/internal/outbox/repo"
	projectrepo "github.com/nico-hua/hooklane/internal/projects/repo"
	"github.com/nico-hua/hooklane/internal/tracing"
	"go.opentelemetry.io/otel/attribute"
)

var (
	errForbidden      = errors.New("只有组织创建者可以重新投递")
	errReplayConflict = errors.New("投递状态或代次已变化，请刷新后重试")
)

type replayResult struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	Generation int32  `json:"generation"`
	RetryCount int32  `json:"retry_count"`
}

// replay 在同一短事务内复核创建者身份、锁定死信并创建下一代调度，提交后由 Relay 发布。
func (s *Service) replay(ctx context.Context, sc scope, id pgtype.UUID, generation int32) (replayResult, error) {
	ctx, span := tracing.Start(ctx, "delivery.replay")
	defer span.End()
	var result replayResult
	var source outboxrepo.CreateNextOutboxesRow
	// 先锁成员记录，防止授权在换代期间被移除。等待投递行锁后必须复核客户端看到的代次。
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		role, err := projectrepo.New(tx).LockProjectMemberRole(ctx, projectrepo.LockProjectMemberRoleParams{
			OrganisationID: sc.orgID, ProjectID: sc.projectID, UserID: sc.userID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		if role != "owner" {
			// 对成员也隐藏路径外的投递，不为无权写入的请求加投递行锁。
			if _, err := visibleDelivery(ctx, tx, sc, id); err != nil {
				return err
			}
			return errForbidden
		}
		q := repo.New(tx)
		current, err := q.LockReplayDelivery(ctx, repo.LockReplayDeliveryParams{ProjectID: sc.projectID, DeliveryID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		if current.Status != "dead_letter" || current.Generation != generation || generation == math.MaxInt32 {
			return errReplayConflict
		}
		updated, err := q.ReplayDelivery(ctx, repo.ReplayDeliveryParams{DeliveryID: id, ProjectID: sc.projectID, Generation: generation})
		if err != nil {
			return err
		}
		tasks, err := outboxrepo.New(tx).CreateNextOutboxes(ctx, []pgtype.UUID{id})
		if err != nil {
			return err
		}
		if len(tasks) != 1 || tasks[0].DeliveryID != id || tasks[0].Generation != updated.Generation {
			return errors.New("未生成对应的新代次重放任务")
		}
		source = tasks[0]
		result = replayResult{ID: updated.ID.String(), Status: updated.Status, Generation: updated.Generation, RetryCount: updated.RetryCount}
		return nil
	})
	if err != nil {
		tracing.Fail(span, "replay_failed")
		return replayResult{}, err
	}
	// 回放请求保留自己的 HTTP 父链，事务提交后用链接指向原始事件。新代次仍继承原始上下文。
	tracing.Link(ctx, source.TraceParent, source.TraceState)
	span.SetAttributes(attribute.String("delivery_id", result.ID), attribute.Int("generation", int(result.Generation)))
	return result, nil
}
