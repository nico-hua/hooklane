-- name: CreateDeliveries :many
INSERT INTO event_deliveries (event_id, endpoint_id, subscription_id, target_url, signing_secret_id)
SELECT sqlc.arg(event_id)::uuid,
       unnest(sqlc.arg(endpoint_ids)::uuid[]),
       unnest(sqlc.arg(subscription_ids)::uuid[]),
       unnest(sqlc.arg(target_urls)::text[]),
       unnest(sqlc.arg(signing_secret_ids)::uuid[])
RETURNING id;

-- name: LockDelivery :one
-- 锁定投递和对应的 Outbox，等到行锁生效后才判断执行租约。端点和订阅的启停不会改变已生成的投递。
WITH locked AS MATERIALIZED (
    SELECT d.status, d.generation, d.lock_token, d.locked_until,
           o.status AS outbox_status, o.generation AS outbox_generation, o.traceparent, o.tracestate,
           ep.name AS endpoint_name,
           p.organisation_id, ep.max_concurrency, ep.rate_limit, ep.rate_limit_burst, ep.circuit_breaker_enabled
    FROM event_deliveries AS d
    JOIN outbox_events AS o ON o.delivery_id = d.id
    JOIN events AS ev ON ev.id = d.event_id
    JOIN projects AS p ON p.id = ev.project_id
    JOIN endpoints AS ep ON ep.id = d.endpoint_id AND ep.project_id = p.id
    JOIN subscriptions AS s ON s.id = d.subscription_id AND s.endpoint_id = ep.id
    WHERE d.id = sqlc.arg(delivery_id) AND o.id = sqlc.arg(outbox_id)
    FOR UPDATE OF d FOR SHARE OF o
)
SELECT status, generation, outbox_status, outbox_generation, endpoint_name,
       COALESCE(traceparent, '')::text AS trace_parent, COALESCE(tracestate, '')::text AS trace_state,
       organisation_id, max_concurrency, rate_limit, rate_limit_burst, circuit_breaker_enabled,
       (lock_token IS NOT NULL AND locked_until IS NOT NULL AND locked_until > clock_timestamp())::boolean AS lease_active
FROM locked;

-- name: ClaimDelivery :one
-- 仅消费当前代次。Relay 完成入队但尚未确认时，允许领取并保留独立的 Outbox 发布租约。
UPDATE event_deliveries AS d
SET status = 'processing', lock_token = gen_random_uuid(),
    locked_until = clock_timestamp() + sqlc.arg(lease_duration)::interval,
    updated_at = clock_timestamp()
FROM outbox_events AS o
WHERE d.id = sqlc.arg(delivery_id) AND d.status = 'pending' AND d.generation = sqlc.arg(generation)
  AND (d.locked_until IS NULL OR d.locked_until <= clock_timestamp())
  AND o.id = sqlc.arg(outbox_id) AND o.delivery_id = d.id AND o.generation = d.generation
  AND o.status IN ('leased', 'published')
RETURNING d.*;

-- name: LockExecution :one
-- 先取得行锁，再读取数据库实时时钟，防止排队等锁期间执行权已失效。
WITH locked AS MATERIALIZED (
    SELECT retry_count, status, generation, lock_token, locked_until
    FROM event_deliveries WHERE id = sqlc.arg(delivery_id)
    FOR UPDATE
)
SELECT retry_count FROM locked
WHERE status = 'processing' AND generation = sqlc.arg(generation)
  AND lock_token = sqlc.arg(lock_token) AND locked_until > clock_timestamp();

-- name: GetExecutionEvent :one
-- 从投递快照读取 URL，端点和订阅只用于核对归属，配置变更不影响历史任务。
SELECT ev.id AS event_id, ev.event_type, ev.data, ev.created_at, d.target_url, d.endpoint_id, d.signing_secret_id
FROM event_deliveries AS d
JOIN events AS ev ON ev.id = d.event_id
JOIN endpoints AS ep ON ep.id = d.endpoint_id AND ep.project_id = ev.project_id
JOIN subscriptions AS s ON s.id = d.subscription_id AND s.endpoint_id = ep.id
WHERE d.id = sqlc.arg(delivery_id);

-- name: FinishDelivery :one
-- 尝试结果写入可能遇到锁等待，在释放执行权前再次确认租约仍有效。
UPDATE event_deliveries
SET status = sqlc.arg(final_status), lock_token = NULL, locked_until = NULL,
    retry_count = retry_count + CASE WHEN sqlc.arg(final_status)::text = 'retry_scheduled' THEN 1 ELSE 0 END,
    next_retry_at = clock_timestamp() + sqlc.narg(retry_delay)::interval,
    updated_at = clock_timestamp()
WHERE id = sqlc.arg(delivery_id) AND status = 'processing'
  AND generation = sqlc.arg(generation) AND lock_token = sqlc.arg(lock_token)
  AND locked_until > clock_timestamp()
RETURNING status, retry_count, next_retry_at;

-- name: DeferDelivery :one
-- 等待发布行锁后重新核对实时租约。只允许尚未开始尝试的当前代次推迟执行。
UPDATE event_deliveries AS d
SET status = 'pending', generation = d.generation + 1,
    lock_token = NULL, locked_until = NULL, next_retry_at = NULL, updated_at = clock_timestamp()
WHERE d.id = sqlc.arg(delivery_id) AND d.status = 'processing'
  AND d.generation = sqlc.arg(generation) AND d.lock_token = sqlc.arg(lock_token)
  AND d.locked_until > clock_timestamp()
  AND NOT EXISTS (SELECT 1 FROM delivery_attempts AS a WHERE a.delivery_id = d.id AND a.generation = d.generation)
RETURNING d.generation;

-- name: LockDueRetries :many
-- 不等待其他调度实例，按部分索引的顺序锁定本批到期行。
SELECT id, generation, retry_count FROM event_deliveries
WHERE status = 'retry_scheduled' AND next_retry_at <= statement_timestamp()
ORDER BY next_retry_at, id
LIMIT sqlc.arg(batch_size)::int
FOR UPDATE SKIP LOCKED;

-- name: AdvanceDueRetries :execrows
-- 原代次已在结果事务关闭。调度只换代，不再次消耗重试预算。
UPDATE event_deliveries AS d
SET status = 'pending', generation = d.generation + 1,
    next_retry_at = NULL, updated_at = clock_timestamp()
FROM (
    SELECT unnest(sqlc.arg(delivery_ids)::uuid[]) AS id,
           unnest(sqlc.arg(generations)::int[]) AS generation
) AS due
WHERE d.id = due.id AND d.generation = due.generation
  AND d.status = 'retry_scheduled' AND d.next_retry_at <= statement_timestamp();

-- name: LockPendingDelivery :one
-- 先锁投递再修改 Outbox，若已有消费者持锁则留待下一轮检查。
SELECT id FROM event_deliveries
WHERE id = sqlc.arg(id) AND generation = sqlc.arg(generation) AND status = 'pending'
FOR UPDATE SKIP LOCKED;

-- name: LockExpiredDeliveries :many
-- 先按执行租约到期顺序锁投递，再锁同代 Outbox。两步都跳过竞争中的行。
WITH expired AS MATERIALIZED (
    SELECT d.id, d.generation, d.lock_token, d.locked_until
    FROM event_deliveries AS d
    WHERE d.status = 'processing' AND d.lock_token IS NOT NULL
      AND d.locked_until <= statement_timestamp()
      -- 只预筛，不在这里锁 Outbox，避免缺少当前调度的历史异常行反复占满批次。
      AND EXISTS (
          SELECT 1 FROM outbox_events AS current_task
          WHERE current_task.delivery_id = d.id AND current_task.generation = d.generation
            AND current_task.status IN ('ready', 'leased', 'published')
      )
    ORDER BY d.locked_until, d.id
    LIMIT sqlc.arg(batch_size)::int
    FOR UPDATE OF d SKIP LOCKED
)
SELECT e.id AS delivery_id, e.generation, e.lock_token, e.locked_until, o.id AS outbox_id
FROM expired AS e
JOIN outbox_events AS o ON o.delivery_id = e.id AND o.generation = e.generation
WHERE o.status IN ('ready', 'leased', 'published')
FOR UPDATE OF o SKIP LOCKED;

-- name: ResetExpiredDeliveries :execrows
-- 仅回收锁定时看到的那份租约，不能覆盖续期或其他代次的执行权。
UPDATE event_deliveries AS d
SET status = 'pending', generation = d.generation + 1,
    lock_token = NULL, locked_until = NULL, next_retry_at = NULL, updated_at = clock_timestamp()
FROM (
    SELECT unnest(sqlc.arg(delivery_ids)::uuid[]) AS id,
           unnest(sqlc.arg(generations)::int[]) AS generation,
           unnest(sqlc.arg(lock_tokens)::uuid[]) AS token,
           unnest(sqlc.arg(deadlines)::timestamptz[]) AS deadline
) AS old
WHERE d.id = old.id AND d.status = 'processing' AND d.generation = old.generation
  AND d.lock_token = old.token AND d.locked_until = old.deadline
  AND d.locked_until <= clock_timestamp();

-- name: GetVisibleEventID :one
SELECT ev.id
FROM events AS ev
JOIN projects AS p ON p.id = ev.project_id
JOIN organisation_members AS m ON m.organisation_id = p.organisation_id
WHERE m.organisation_id = sqlc.arg(organisation_id) AND m.user_id = sqlc.arg(user_id)
  AND ev.project_id = sqlc.arg(project_id) AND ev.id = sqlc.arg(event_id);

-- name: CountDeliveries :one
SELECT count(*)
FROM event_deliveries AS d
JOIN endpoints AS ep ON ep.id = d.endpoint_id
JOIN subscriptions AS s ON s.id = d.subscription_id AND s.endpoint_id = ep.id
WHERE d.event_id = sqlc.arg(event_id) AND ep.project_id = sqlc.arg(project_id);

-- name: ListDeliveries :many
SELECT sqlc.embed(d), ep.name AS endpoint_name
FROM event_deliveries AS d
JOIN endpoints AS ep ON ep.id = d.endpoint_id
JOIN subscriptions AS s ON s.id = d.subscription_id AND s.endpoint_id = ep.id
WHERE d.event_id = sqlc.arg(event_id) AND ep.project_id = sqlc.arg(project_id)
ORDER BY d.created_at DESC, d.id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::bigint;

-- name: GetVisibleDelivery :one
SELECT sqlc.embed(d), ep.name AS endpoint_name, ev.event_type
FROM event_deliveries AS d
JOIN events AS ev ON ev.id = d.event_id
JOIN projects AS p ON p.id = ev.project_id
JOIN organisation_members AS m ON m.organisation_id = p.organisation_id
JOIN endpoints AS ep ON ep.id = d.endpoint_id AND ep.project_id = p.id
JOIN subscriptions AS s ON s.id = d.subscription_id AND s.endpoint_id = ep.id
WHERE m.organisation_id = sqlc.arg(organisation_id) AND m.user_id = sqlc.arg(user_id)
  AND p.id = sqlc.arg(project_id) AND d.id = sqlc.arg(delivery_id);

-- name: CountProjectDeliveries :one
SELECT count(*)
FROM event_deliveries AS d
JOIN events AS ev ON ev.id = d.event_id
JOIN endpoints AS ep ON ep.id = d.endpoint_id AND ep.project_id = ev.project_id
JOIN subscriptions AS s ON s.id = d.subscription_id AND s.endpoint_id = ep.id
WHERE ev.project_id = sqlc.arg(project_id)
  AND (sqlc.narg(status)::text IS NULL OR d.status = sqlc.narg(status))
  AND (sqlc.narg(endpoint_id)::uuid IS NULL OR d.endpoint_id = sqlc.narg(endpoint_id))
  AND (sqlc.narg(event_type)::text IS NULL OR ev.event_type = sqlc.narg(event_type));

-- name: ListProjectDeliveries :many
SELECT sqlc.embed(d), ep.name AS endpoint_name, ev.event_type
FROM event_deliveries AS d
JOIN events AS ev ON ev.id = d.event_id
JOIN endpoints AS ep ON ep.id = d.endpoint_id AND ep.project_id = ev.project_id
JOIN subscriptions AS s ON s.id = d.subscription_id AND s.endpoint_id = ep.id
WHERE ev.project_id = sqlc.arg(project_id)
  AND (sqlc.narg(status)::text IS NULL OR d.status = sqlc.narg(status))
  AND (sqlc.narg(endpoint_id)::uuid IS NULL OR d.endpoint_id = sqlc.narg(endpoint_id))
  AND (sqlc.narg(event_type)::text IS NULL OR ev.event_type = sqlc.narg(event_type))
ORDER BY d.created_at DESC, d.id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::bigint;

-- name: LockReplayDelivery :one
-- 只锁本项目内的投递。等待其他重放提交后，读取最新的状态和代次。
SELECT d.status, d.generation
FROM event_deliveries AS d
JOIN events AS ev ON ev.id = d.event_id
JOIN endpoints AS ep ON ep.id = d.endpoint_id AND ep.project_id = ev.project_id
JOIN subscriptions AS s ON s.id = d.subscription_id AND s.endpoint_id = ep.id
WHERE ev.project_id = sqlc.arg(project_id) AND d.id = sqlc.arg(delivery_id)
FOR UPDATE OF d;

-- name: ReplayDelivery :one
-- 保留事件、地址和签名快照，新代次的业务重试预算从零开始。
UPDATE event_deliveries AS d
SET status = 'pending', generation = d.generation + 1, retry_count = 0,
    next_retry_at = NULL, lock_token = NULL, locked_until = NULL, updated_at = clock_timestamp()
FROM events AS ev
WHERE d.id = sqlc.arg(delivery_id) AND d.event_id = ev.id AND ev.project_id = sqlc.arg(project_id)
  AND d.status = 'dead_letter' AND d.generation = sqlc.arg(generation)
RETURNING d.id, d.status, d.generation, d.retry_count;
