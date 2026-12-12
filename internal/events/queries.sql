-- name: LockEventProjectRole :one
SELECT m.role_type
FROM projects AS p
JOIN organisation_members AS m ON m.organisation_id = p.organisation_id
WHERE p.organisation_id = sqlc.arg(organisation_id) AND p.id = sqlc.arg(project_id)
  AND m.user_id = sqlc.arg(user_id)
FOR SHARE OF m, p;

-- name: InsertEvent :one
INSERT INTO events (project_id, event_type, data, idempotency_key, request_hash)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (project_id, idempotency_key) DO NOTHING
RETURNING id;

-- name: GetEventByKey :one
SELECT id, project_id, event_type, matched_count, created_at, routed_at, request_hash
FROM events
WHERE project_id = $1 AND idempotency_key = $2;

-- name: CompleteRouting :one
UPDATE events
SET matched_count = sqlc.arg(matched_count), routed_at = clock_timestamp()
WHERE id = sqlc.arg(id) AND project_id = sqlc.arg(project_id)
RETURNING id, project_id, event_type, matched_count, created_at, routed_at;

-- name: CountEvents :one
SELECT count(*) FROM events
WHERE project_id = sqlc.arg(project_id)
  AND (sqlc.narg(event_type)::text IS NULL OR event_type = sqlc.narg(event_type));

-- name: ListEvents :many
SELECT id, project_id, event_type, matched_count, created_at, routed_at
FROM events
WHERE project_id = sqlc.arg(project_id)
  AND (sqlc.narg(event_type)::text IS NULL OR event_type = sqlc.narg(event_type))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::bigint;

-- name: GetVisibleEvent :one
SELECT e.id, e.project_id, e.event_type, e.matched_count, e.created_at, e.routed_at,
       e.idempotency_key, e.data
FROM events AS e
JOIN projects AS p ON p.id = e.project_id
JOIN organisation_members AS m ON m.organisation_id = p.organisation_id
WHERE m.organisation_id = sqlc.arg(organisation_id) AND m.user_id = sqlc.arg(user_id)
  AND e.project_id = sqlc.arg(project_id) AND e.id = sqlc.arg(id);
