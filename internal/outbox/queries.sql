-- name: CreateOutboxEvents :execrows
INSERT INTO outbox_events (delivery_id)
SELECT unnest(sqlc.arg(delivery_ids)::uuid[]);

-- name: ClaimOutboxEvents :many
-- 两类到期任务共用一个领取上限，其他实例已锁定的行留给其当前事务处理。
WITH due AS (
    SELECT id, CASE WHEN status = 'ready' THEN available_at ELSE locked_until END AS due_at
    FROM outbox_events
    WHERE (status = 'ready' AND available_at <= statement_timestamp())
       OR (status = 'leased' AND locked_until <= statement_timestamp())
    ORDER BY due_at, id
    LIMIT sqlc.arg(batch_size)::int
    FOR UPDATE SKIP LOCKED
), claimed AS (
    UPDATE outbox_events AS o
    SET status = 'leased',
        lock_token = gen_random_uuid(),
        locked_until = clock_timestamp() + sqlc.arg(lease_duration)::interval,
        publish_attempts = o.publish_attempts + 1,
        updated_at = clock_timestamp()
    FROM due
    WHERE o.id = due.id
    RETURNING o.id, o.delivery_id, o.generation, o.lock_token, o.publish_attempts
)
SELECT c.id, c.delivery_id, c.generation, c.lock_token, c.publish_attempts
FROM claimed AS c JOIN due ON due.id = c.id
ORDER BY due.due_at, c.id;

-- name: MarkOutboxPublished :execrows
-- 取得行锁后再用数据库实时时钟校验租约，避免把锁等待时间误当作有效期。
WITH owned AS MATERIALIZED (
    SELECT t.id, t.locked_until FROM outbox_events AS t
    WHERE t.id = sqlc.arg(id) AND t.status = 'leased' AND t.lock_token = sqlc.arg(lock_token)
    FOR UPDATE
)
UPDATE outbox_events AS o
SET status = 'published', published_at = clock_timestamp(), updated_at = clock_timestamp(),
    locked_until = NULL, lock_token = NULL, last_error = NULL
FROM owned
WHERE o.id = owned.id AND owned.locked_until > clock_timestamp();

-- name: ReleaseOutboxEvent :execrows
WITH owned AS MATERIALIZED (
    SELECT t.id, t.locked_until FROM outbox_events AS t
    WHERE t.id = sqlc.arg(id) AND t.status = 'leased' AND t.lock_token = sqlc.arg(lock_token)
    FOR UPDATE
)
UPDATE outbox_events AS o
SET status = 'ready', available_at = clock_timestamp() + sqlc.arg(retry_delay)::interval,
    locked_until = NULL, lock_token = NULL, last_error = sqlc.arg(last_error),
    updated_at = clock_timestamp()
FROM owned
WHERE o.id = owned.id AND owned.locked_until > clock_timestamp();
