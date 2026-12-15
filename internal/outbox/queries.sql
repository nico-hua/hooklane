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

-- name: ListPendingPublications :many
-- 本轮遍历固定截止时间，持续入队也能走到末尾并回到队首。检查 Redis 时不持有行锁。
WITH bounds AS (
    SELECT COALESCE(sqlc.narg(cutoff)::timestamptz, statement_timestamp() - sqlc.arg(pending_timeout)::interval)::timestamptz AS scan_cutoff
)
SELECT o.id, o.delivery_id, o.generation, o.published_at, o.publish_attempts, bounds.scan_cutoff
FROM outbox_events AS o
JOIN event_deliveries AS d ON d.id = o.delivery_id AND d.generation = o.generation
CROSS JOIN bounds
WHERE o.status = 'published' AND d.status = 'pending'
  AND o.published_at < bounds.scan_cutoff
  AND (o.published_at, o.id) > (COALESCE(sqlc.narg(after_time)::timestamptz, '-infinity'::timestamptz), sqlc.arg(after_id)::uuid)
ORDER BY o.published_at, o.id
LIMIT sqlc.arg(batch_size)::int;

-- name: ResetPublishedOutbox :execrows
-- 调用方已先锁定待投递行。用原发布时间和次数排除并发重新发布后的同代任务。
UPDATE outbox_events
SET status = 'ready', available_at = clock_timestamp(), published_at = NULL,
    locked_until = NULL, lock_token = NULL, updated_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND delivery_id = sqlc.arg(delivery_id)
  AND generation = sqlc.arg(generation) AND status = 'published'
  AND published_at = sqlc.arg(published_at) AND publish_attempts = sqlc.arg(publish_attempts);

-- name: LockExecutionOutbox :one
-- 消费者可能先于发布确认完成，或在入队结果不明时遇到已释放的发布租约。
SELECT id FROM outbox_events
WHERE delivery_id = sqlc.arg(delivery_id) AND generation = sqlc.arg(generation)
  AND status IN ('ready', 'leased', 'published')
FOR UPDATE;

-- name: CloseOutboxes :execrows
-- 仅关闭本事务已锁定的旧调度，保留历史发布时间及发布次数。
UPDATE outbox_events
SET status = 'closed', lock_token = NULL, locked_until = NULL, updated_at = clock_timestamp()
WHERE id = ANY(sqlc.arg(outbox_ids)::uuid[]) AND status IN ('ready', 'leased', 'published');

-- name: CreateDeferredOutbox :execrows
-- 领取方不等待，交给 Relay 在数据库时钟到期后发布新代次。
INSERT INTO outbox_events (delivery_id, generation, available_at)
VALUES (sqlc.arg(delivery_id), sqlc.arg(generation), clock_timestamp() + sqlc.arg(delay)::interval);

-- name: CreateNextOutboxes :many
-- 从同一事务刚推进的投递读取新代次，唯一约束冲突必须回滚整个批次。
INSERT INTO outbox_events (delivery_id, generation)
SELECT id, generation FROM event_deliveries
WHERE id = ANY(sqlc.arg(delivery_ids)::uuid[]) AND status = 'pending'
RETURNING id, delivery_id, generation;
