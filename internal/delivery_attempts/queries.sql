-- name: StartAttempt :one
-- 调用方已锁定投递和同代 Outbox，前一代未创建尝试时不占用序号。
INSERT INTO delivery_attempts (delivery_id, generation, attempt_number)
SELECT d.id, d.generation, COALESCE((
    SELECT max(a.attempt_number) FROM delivery_attempts AS a WHERE a.delivery_id = d.id
), 0) + 1
FROM event_deliveries AS d
WHERE d.id = sqlc.arg(delivery_id) AND d.generation = sqlc.arg(generation)
  AND d.status = 'processing' AND d.lock_token = sqlc.arg(lock_token)
  AND d.locked_until > clock_timestamp()
ON CONFLICT (delivery_id, generation) DO NOTHING
RETURNING id, attempt_number, started_at;

-- name: HasAttempt :one
-- 插入没有返回记录时，区分同代已执行和数据库意外跳过写入。
SELECT EXISTS (
    SELECT 1 FROM delivery_attempts
    WHERE delivery_id = sqlc.arg(delivery_id) AND generation = sqlc.arg(generation)
);

-- name: FinishAttempt :execrows
UPDATE delivery_attempts
SET status = sqlc.arg(status), http_status_code = sqlc.narg(http_status_code),
    response_body = sqlc.narg(response_body), error_message = sqlc.narg(error_message),
    duration_ms = sqlc.arg(duration_ms), completed_at = clock_timestamp()
WHERE id = sqlc.arg(attempt_id) AND delivery_id = sqlc.arg(delivery_id)
  AND generation = sqlc.arg(generation) AND status = 'processing';

-- name: InterruptAttempts :one
-- 只结束本次锁定的过期代次。尚未创建尝试允许跳过，存在的尝试必须全部更新。
WITH interrupted AS MATERIALIZED (
    SELECT a.id FROM delivery_attempts AS a
    JOIN event_deliveries AS d ON d.id = a.delivery_id AND d.generation = a.generation
    WHERE d.id = ANY(sqlc.arg(delivery_ids)::uuid[]) AND a.status = 'processing'
    FOR UPDATE OF a
), changed AS (
    UPDATE delivery_attempts AS a
    SET status = 'unknown', error_message = 'execution_interrupted', completed_at = clock_timestamp()
    FROM interrupted AS i WHERE a.id = i.id
    RETURNING a.id
)
SELECT (SELECT count(*) FROM interrupted)::bigint AS expected,
       (SELECT count(*) FROM changed)::bigint AS updated;

-- name: CountAttempts :one
SELECT count(*) FROM delivery_attempts WHERE delivery_id = sqlc.arg(delivery_id);

-- name: ListAttempts :many
-- 仅公开执行时已脱敏的摘要，按本投递的连续尝试序号倒序读取所有代次。
SELECT id, delivery_id, generation, attempt_number, status, http_status_code,
       response_body, error_message, duration_ms, started_at, completed_at
FROM delivery_attempts
WHERE delivery_id = sqlc.arg(delivery_id)
ORDER BY attempt_number DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::bigint;
