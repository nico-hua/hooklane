-- name: CreateDeliveries :many
INSERT INTO event_deliveries (event_id, endpoint_id, subscription_id, target_url)
SELECT sqlc.arg(event_id)::uuid,
       unnest(sqlc.arg(endpoint_ids)::uuid[]),
       unnest(sqlc.arg(subscription_ids)::uuid[]),
       unnest(sqlc.arg(target_urls)::text[])
RETURNING id;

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
