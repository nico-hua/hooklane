-- name: CreateDeliveries :many
INSERT INTO event_deliveries (event_id, endpoint_id, subscription_id, target_url)
SELECT sqlc.arg(event_id)::uuid,
       unnest(sqlc.arg(endpoint_ids)::uuid[]),
       unnest(sqlc.arg(subscription_ids)::uuid[]),
       unnest(sqlc.arg(target_urls)::text[])
RETURNING id;

-- name: LockDelivery :one
-- 锁定投递和对应的 Outbox，等到行锁生效后才判断执行租约。端点和订阅的启停不会改变已生成的投递。
WITH locked AS MATERIALIZED (
    SELECT d.status, d.generation, d.lock_token, d.locked_until,
           o.status AS outbox_status, o.generation AS outbox_generation, ep.name AS endpoint_name
    FROM event_deliveries AS d
    JOIN outbox_events AS o ON o.delivery_id = d.id
    JOIN events AS ev ON ev.id = d.event_id
    JOIN endpoints AS ep ON ep.id = d.endpoint_id AND ep.project_id = ev.project_id
    JOIN subscriptions AS s ON s.id = d.subscription_id AND s.endpoint_id = ep.id
    WHERE d.id = sqlc.arg(delivery_id) AND o.id = sqlc.arg(outbox_id)
    FOR UPDATE OF d FOR SHARE OF o
)
SELECT status, generation, outbox_status, outbox_generation, endpoint_name,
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
SELECT sqlc.embed(d), ep.name AS endpoint_name
FROM event_deliveries AS d
JOIN events AS ev ON ev.id = d.event_id
JOIN projects AS p ON p.id = ev.project_id
JOIN organisation_members AS m ON m.organisation_id = p.organisation_id
JOIN endpoints AS ep ON ep.id = d.endpoint_id AND ep.project_id = p.id
JOIN subscriptions AS s ON s.id = d.subscription_id AND s.endpoint_id = ep.id
WHERE m.organisation_id = sqlc.arg(organisation_id) AND m.user_id = sqlc.arg(user_id)
  AND p.id = sqlc.arg(project_id) AND d.id = sqlc.arg(delivery_id);
