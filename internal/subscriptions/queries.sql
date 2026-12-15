-- name: GetVisibleSubscription :one
SELECT s.id, e.id AS endpoint_id, s.event_types, s.status, s.created_at, s.updated_at
FROM endpoints AS e
JOIN projects AS p ON p.id = e.project_id
JOIN organisation_members AS m ON m.organisation_id = p.organisation_id
LEFT JOIN subscriptions AS s ON s.endpoint_id = e.id
WHERE m.organisation_id = sqlc.arg(organisation_id) AND m.user_id = sqlc.arg(user_id)
  AND e.project_id = sqlc.arg(project_id) AND e.id = sqlc.arg(endpoint_id);

-- name: CreateSubscription :one
INSERT INTO subscriptions (endpoint_id, event_types)
VALUES ($1, $2)
RETURNING *;

-- name: UpdateSubscription :one
UPDATE subscriptions
SET event_types = COALESCE(sqlc.narg(event_types)::text[], event_types),
    status = COALESCE(sqlc.narg(status)::text, status),
    updated_at = clock_timestamp()
WHERE endpoint_id = sqlc.arg(endpoint_id)
RETURNING *;

-- name: MatchSubscriptions :many
SELECT s.id AS subscription_id, e.id AS endpoint_id, e.target_url, k.id AS signing_secret_id
FROM endpoints AS e
JOIN subscriptions AS s ON s.endpoint_id = e.id
LEFT JOIN endpoint_secrets AS k ON k.endpoint_id = e.id
WHERE e.project_id = sqlc.arg(project_id)
  AND e.status = 'active' AND s.status = 'active'
  AND (sqlc.arg(event_type)::text = ANY(s.event_types) OR '*' = ANY(s.event_types))
ORDER BY e.id;
