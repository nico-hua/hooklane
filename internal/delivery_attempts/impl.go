// Package deliveryattempts 在投递服务持有的事务内维护每次执行的独立记录。
package deliveryattempts

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nico-hua/hooklane/internal/delivery_attempts/repo"
)

// Result 只携带处理后的响应摘要和固定错误类别，不保存原始请求或底层网络错误。
type Result struct {
	Status         string
	HTTPStatusCode int
	ResponseBody   string
	ErrorMessage   string
	Duration       time.Duration
	HTTPDuration   time.Duration
}

// Finish 仅允许结束本次投递仍在执行的尝试，调用方必须先锁定投递和同代 Outbox。
func Finish(ctx context.Context, tx pgx.Tx, id, deliveryID pgtype.UUID, generation int32, result Result) error {
	n, err := repo.New(tx).FinishAttempt(ctx, repo.FinishAttemptParams{
		AttemptID: id, DeliveryID: deliveryID, Generation: generation, Status: result.Status,
		HttpStatusCode: pgtype.Int4{Int32: int32(result.HTTPStatusCode), Valid: result.HTTPStatusCode != 0},
		ResponseBody:   pgtype.Text{String: result.ResponseBody, Valid: result.ResponseBody != ""},
		ErrorMessage:   pgtype.Text{String: result.ErrorMessage, Valid: result.ErrorMessage != ""},
		DurationMs:     pgtype.Int8{Int64: result.Duration.Milliseconds(), Valid: true},
	})
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("投递尝试未按预期完成")
	}
	return nil
}

// Interrupt 在恢复事务推进代次前，将已有尝试标为未知，返回实际结束的尝试数供提交后统计。
func Interrupt(ctx context.Context, tx pgx.Tx, ids []pgtype.UUID) (int64, error) {
	count, err := repo.New(tx).InterruptAttempts(ctx, ids)
	if err != nil {
		return 0, err
	}
	if count.Expected != count.Updated {
		return 0, errors.New("未完整记录中断的投递尝试")
	}
	return count.Updated, nil
}

// Attempt 仅公开已脱敏的执行记录，可空字段保留未收到响应或尚未完成的语义。
type Attempt struct {
	ID             string     `json:"id"`
	DeliveryID     string     `json:"delivery_id"`
	Generation     int32      `json:"generation"`
	AttemptNumber  int32      `json:"attempt_number"`
	Status         string     `json:"status"`
	HTTPStatusCode *int32     `json:"http_status_code"`
	ResponseBody   *string    `json:"response_body"`
	ErrorMessage   *string    `json:"error_message"`
	DurationMS     *int64     `json:"duration_ms"`
	StartedAt      time.Time  `json:"started_at"`
	CompletedAt    *time.Time `json:"completed_at"`
}

// List 在调用方已确认投递归属的事务内读取跨代时间线，序号从最新到最早。
func List(ctx context.Context, tx pgx.Tx, id pgtype.UUID, limit int32, offset int64) ([]Attempt, int64, error) {
	q := repo.New(tx)
	total, err := q.CountAttempts(ctx, id)
	if err != nil || offset >= total {
		return []Attempt{}, total, err
	}
	rows, err := q.ListAttempts(ctx, repo.ListAttemptsParams{DeliveryID: id, PageLimit: limit, PageOffset: offset})
	if err != nil {
		return nil, 0, err
	}
	items := make([]Attempt, 0, len(rows))
	for _, row := range rows {
		item := Attempt{
			ID: row.ID.String(), DeliveryID: row.DeliveryID.String(), Generation: row.Generation,
			AttemptNumber: row.AttemptNumber, Status: row.Status, StartedAt: row.StartedAt.Time,
		}
		if row.HttpStatusCode.Valid {
			item.HTTPStatusCode = &row.HttpStatusCode.Int32
		}
		if row.ResponseBody.Valid {
			item.ResponseBody = &row.ResponseBody.String
		}
		if row.ErrorMessage.Valid {
			item.ErrorMessage = &row.ErrorMessage.String
		}
		if row.DurationMs.Valid {
			item.DurationMS = &row.DurationMs.Int64
		}
		if row.CompletedAt.Valid {
			item.CompletedAt = &row.CompletedAt.Time
		}
		items = append(items, item)
	}
	return items, total, nil
}
