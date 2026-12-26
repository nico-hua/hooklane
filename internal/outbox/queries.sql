-- name: OutboxCleanupCutoff :one
-- 每轮只读取一次数据库时钟，后续批次沿用该截止时间。
SELECT (statement_timestamp() - sqlc.arg(retention)::interval)::timestamptz AS cutoff;

-- name: CountExpiredOutboxes :one
SELECT count(*)
FROM outbox_events AS o
JOIN event_deliveries AS d ON d.id = o.delivery_id
WHERE o.status = 'closed' AND d.status = 'succeeded'
  AND o.updated_at < sqlc.arg(cutoff)::timestamptz
  AND d.updated_at < sqlc.arg(cutoff)::timestamptz
  AND o.generation <= d.generation;

-- name: DeleteExpiredOutboxes :execrows
-- succeeded 是不可重放的终态。只锁本批 Outbox，不与投递、重试和恢复流程反向争用投递锁。
WITH expired AS (
    SELECT o.id
    FROM outbox_events AS o
    JOIN event_deliveries AS d ON d.id = o.delivery_id
    WHERE o.status = 'closed' AND d.status = 'succeeded'
      AND o.updated_at < sqlc.arg(cutoff)::timestamptz
      AND d.updated_at < sqlc.arg(cutoff)::timestamptz
      AND o.generation <= d.generation
    ORDER BY o.updated_at, o.id
    LIMIT sqlc.arg(batch_size)::int
    FOR UPDATE OF o SKIP LOCKED
)
-- 以有界主键数组定位已锁定的行，避免批量删除时再对目标表做全表哈希连接。
DELETE FROM outbox_events AS target
WHERE target.id = ANY(ARRAY(SELECT e.id FROM expired AS e));

-- name: DueBacklog :one
-- 与 Relay 领取条件保持一致，包括过期且尚未重新领取的发布租约。空队列的等待时间为零。
SELECT count(*)::bigint AS ready,
       COALESCE(extract(epoch FROM statement_timestamp() - min(due_at)), 0)::double precision AS oldest_seconds
FROM (
    SELECT available_at AS due_at FROM outbox_events
    WHERE status = 'ready' AND available_at <= statement_timestamp()
    UNION ALL
    SELECT locked_until FROM outbox_events
    WHERE status = 'leased' AND locked_until <= statement_timestamp()
) AS due;

-- name: CreateOutboxEvents :execrows
INSERT INTO outbox_events (delivery_id, organisation_id, traceparent, tracestate)
SELECT d.id, p.organisation_id, NULLIF(sqlc.arg(trace_parent)::text, ''), NULLIF(sqlc.arg(trace_state)::text, '')
FROM unnest(sqlc.arg(delivery_ids)::uuid[]) AS batch(id)
JOIN event_deliveries AS d ON d.id = batch.id
JOIN events AS e ON e.id = d.event_id
JOIN projects AS p ON p.id = e.project_id;

-- name: ClaimOutboxEvents :many
-- 每步只锁下一个组织最早到期的一条任务，越过末尾再从头开始。
-- 同一事务可以再次锁住自己的行，因此显式排除本批已选 ID。递归深度受发布并发上限约束。
WITH RECURSIVE turns AS (
    SELECT 0 AS seq, COALESCE(sqlc.narg(after_organisation_id)::uuid, 'ffffffff-ffff-ffff-ffff-ffffffffffff'::uuid) AS organisation_id,
           NULL::uuid AS id, ARRAY[]::uuid[] AS taken
    UNION ALL
    SELECT t.seq + 1, COALESCE(fwd.organisation_id, wrap.organisation_id),
           COALESCE(fwd.id, wrap.id), array_append(t.taken, COALESCE(fwd.id, wrap.id))
    FROM turns AS t
    LEFT JOIN LATERAL (
        SELECT o.id, o.organisation_id
        FROM outbox_events AS o
        WHERE o.organisation_id > t.organisation_id
          AND o.status IN ('ready', 'leased')
          AND (CASE WHEN o.status = 'ready' THEN o.available_at ELSE o.locked_until END) <= statement_timestamp()
          AND o.id <> ALL(t.taken)
        ORDER BY o.organisation_id, CASE WHEN o.status = 'ready' THEN o.available_at ELSE o.locked_until END, o.id
        LIMIT 1 FOR UPDATE OF o SKIP LOCKED
    ) AS fwd ON true
    LEFT JOIN LATERAL (
        SELECT o.id, o.organisation_id
        FROM outbox_events AS o
        WHERE fwd.id IS NULL
          AND o.organisation_id <= t.organisation_id
          AND o.status IN ('ready', 'leased')
          AND (CASE WHEN o.status = 'ready' THEN o.available_at ELSE o.locked_until END) <= statement_timestamp()
          AND o.id <> ALL(t.taken)
        ORDER BY o.organisation_id, CASE WHEN o.status = 'ready' THEN o.available_at ELSE o.locked_until END, o.id
        LIMIT 1 FOR UPDATE OF o SKIP LOCKED
    ) AS wrap ON true
    WHERE t.seq < sqlc.arg(batch_size)::int AND (fwd.id IS NOT NULL OR wrap.id IS NOT NULL)
), claimed AS (
    UPDATE outbox_events AS o
    SET status = 'leased',
        lock_token = gen_random_uuid(),
        locked_until = clock_timestamp() + sqlc.arg(lease_duration)::interval,
        publish_attempts = o.publish_attempts + 1,
        updated_at = clock_timestamp()
    FROM turns AS t
    WHERE o.id = t.id AND o.organisation_id = t.organisation_id
      AND ((o.status = 'ready' AND o.available_at <= statement_timestamp())
        OR (o.status = 'leased' AND o.locked_until <= statement_timestamp()))
    RETURNING o.id, o.delivery_id, o.generation, o.lock_token, o.publish_attempts, o.organisation_id,
              o.traceparent, o.tracestate
)
SELECT c.id, c.delivery_id, c.generation, c.lock_token, c.publish_attempts, c.organisation_id,
       COALESCE(c.traceparent, '')::text AS trace_parent, COALESCE(c.tracestate, '')::text AS trace_state
FROM claimed AS c JOIN turns AS t ON t.id = c.id
ORDER BY t.seq;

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
SELECT o.id, o.delivery_id, o.generation, o.published_at, o.publish_attempts, bounds.scan_cutoff,
       COALESCE(o.traceparent, '')::text AS trace_parent, COALESCE(o.tracestate, '')::text AS trace_state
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
INSERT INTO outbox_events (delivery_id, generation, organisation_id, available_at, traceparent, tracestate)
SELECT o.delivery_id, sqlc.arg(generation)::int, o.organisation_id, clock_timestamp() + sqlc.arg(delay)::interval,
       o.traceparent, o.tracestate
FROM outbox_events AS o
WHERE o.delivery_id = sqlc.arg(delivery_id) AND o.generation = sqlc.arg(generation)::int - 1;

-- name: CreateNextOutboxes :many
-- 从同一事务刚推进的投递读取新代次，唯一约束冲突必须回滚整个批次。
INSERT INTO outbox_events (delivery_id, generation, organisation_id, traceparent, tracestate)
SELECT d.id, d.generation, o.organisation_id, o.traceparent, o.tracestate
FROM event_deliveries AS d
JOIN outbox_events AS o ON o.delivery_id = d.id AND o.generation = d.generation - 1
WHERE d.id = ANY(sqlc.arg(delivery_ids)::uuid[]) AND d.status = 'pending'
RETURNING id, delivery_id, generation,
          COALESCE(traceparent, '')::text AS trace_parent, COALESCE(tracestate, '')::text AS trace_state;
