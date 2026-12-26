package producer

import (
	"context"

	"github.com/nico-hua/hooklane/internal/outbox/repo"
)

// claim 在单条 SQL 中按组织轮转领取。批次串行推进游标，发布协程的完成顺序不影响下次起点。
func (r *Relay) claim(ctx context.Context, limit int) ([]repo.ClaimOutboxEventsRow, error) {
	ctx, cancel := context.WithTimeout(ctx, r.dbTimeout())
	defer cancel()
	rows, err := r.queries.ClaimOutboxEvents(ctx, repo.ClaimOutboxEventsParams{
		AfterOrganisationID: r.cursor,
		BatchSize:           int32(limit),
		LeaseDuration:       interval(r.cfg.LeaseDuration),
	})
	if err != nil {
		return nil, err
	}
	// 空闲、背压及查询失败都不能重置游标。读完结果时隐式领取事务已经提交。
	if len(rows) > 0 {
		r.cursor = rows[len(rows)-1].OrganisationID
	}
	return rows, nil
}
