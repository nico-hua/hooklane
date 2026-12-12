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

// Interrupt 在恢复事务推进代次前，将已经开始但未留下结果的尝试标为未知。
func Interrupt(ctx context.Context, tx pgx.Tx, ids []pgtype.UUID) error {
	complete, err := repo.New(tx).InterruptAttempts(ctx, ids)
	if err != nil {
		return err
	}
	if !complete {
		return errors.New("未完整记录中断的投递尝试")
	}
	return nil
}
