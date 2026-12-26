-- name: LockEndpointMemberRole :one
SELECT m.role_type
FROM organisation_members AS m
JOIN projects AS p ON p.organisation_id = m.organisation_id
WHERE m.organisation_id = sqlc.arg(organisation_id) AND m.user_id = sqlc.arg(user_id)
  AND p.id = sqlc.arg(project_id)
  AND (sqlc.narg(endpoint_id)::uuid IS NULL OR EXISTS (
      SELECT 1 FROM endpoints AS e WHERE e.project_id = p.id AND e.id = sqlc.narg(endpoint_id)
  ))
FOR SHARE OF m, p;

-- name: CreateEndpoint :one
INSERT INTO endpoints (project_id, name, target_url, description, rate_limit, rate_limit_burst, circuit_breaker_enabled, max_concurrency)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: UpdateEndpoint :one
UPDATE endpoints
SET name = COALESCE(sqlc.narg(name)::text, name),
    target_url = COALESCE(sqlc.narg(target_url)::text, target_url),
    description = COALESCE(sqlc.narg(description)::text, description),
    status = COALESCE(sqlc.narg(status)::text, status),
    rate_limit = COALESCE(sqlc.narg(rate_limit)::integer, rate_limit),
    rate_limit_burst = COALESCE(sqlc.narg(rate_limit_burst)::integer, rate_limit_burst),
    circuit_breaker_enabled = COALESCE(sqlc.narg(circuit_breaker_enabled)::boolean, circuit_breaker_enabled),
    max_concurrency = COALESCE(sqlc.narg(max_concurrency)::integer, max_concurrency),
    updated_at = clock_timestamp()
WHERE project_id = sqlc.arg(project_id) AND id = sqlc.arg(id)
RETURNING *;

-- name: HasEndpointSecret :one
SELECT EXISTS(SELECT 1 FROM endpoint_secrets WHERE endpoint_id = $1);

-- name: CountEndpoints :one
SELECT count(*) FROM endpoints
WHERE project_id = sqlc.arg(project_id);

-- name: ListEndpoints :many
SELECT sqlc.embed(e), (k.id IS NOT NULL)::boolean AS signing_enabled
FROM endpoints AS e
LEFT JOIN endpoint_secrets AS k ON k.endpoint_id = e.id
WHERE e.project_id = sqlc.arg(project_id)
ORDER BY e.created_at DESC, e.id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::bigint;

-- name: GetVisibleEndpoint :one
SELECT sqlc.embed(e), (k.id IS NOT NULL)::boolean AS signing_enabled
FROM endpoints AS e
LEFT JOIN endpoint_secrets AS k ON k.endpoint_id = e.id
JOIN projects AS p ON p.id = e.project_id
JOIN organisation_members AS m ON m.organisation_id = p.organisation_id
WHERE m.organisation_id = sqlc.arg(organisation_id) AND m.user_id = sqlc.arg(user_id)
  AND e.project_id = sqlc.arg(project_id) AND e.id = sqlc.arg(id);
