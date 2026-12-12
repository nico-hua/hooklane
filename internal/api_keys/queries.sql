-- name: GetProjectRole :one
SELECT m.role_type FROM projects AS p
JOIN organisation_members AS m ON m.organisation_id = p.organisation_id
WHERE p.organisation_id = sqlc.arg(organisation_id) AND p.id = sqlc.arg(project_id)
  AND m.user_id = sqlc.arg(user_id);

-- name: CreateAPIKey :one
INSERT INTO api_keys (project_id, name, key_prefix, key_hash, created_by, expires_at)
SELECT sqlc.arg(project_id), sqlc.arg(name), sqlc.arg(key_prefix), sqlc.arg(key_hash),
       sqlc.arg(created_by), sqlc.narg(expires_at)::timestamptz
WHERE sqlc.narg(expires_at)::timestamptz IS NULL OR sqlc.narg(expires_at) > clock_timestamp()
RETURNING id, created_at, expires_at;

-- name: CountAPIKeys :one
SELECT count(*) FROM api_keys WHERE project_id = $1;

-- name: ListAPIKeys :many
SELECT id, project_id, name, key_prefix, created_at, expires_at, revoked_at,
       CASE WHEN revoked_at IS NOT NULL THEN 'revoked'
            WHEN expires_at <= statement_timestamp() THEN 'expired'
            ELSE 'active' END::text AS status
FROM api_keys
WHERE project_id = sqlc.arg(project_id)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::bigint;

-- name: RevokeAPIKey :execrows
UPDATE api_keys SET revoked_at = coalesce(revoked_at, clock_timestamp())
WHERE project_id = sqlc.arg(project_id) AND id = sqlc.arg(id);

-- name: GetCredential :one
SELECT id, project_id, key_hash,
       (revoked_at IS NULL AND (expires_at IS NULL OR expires_at > clock_timestamp()))::boolean AS active
FROM api_keys WHERE key_prefix = $1;

-- name: LockKeyForEvent :one
-- 先获取共享行锁，再按实际取锁时间判断有效期，避免等待期间过期的密钥被放行。
WITH locked AS MATERIALIZED (
    SELECT id, expires_at, revoked_at FROM api_keys
    WHERE id = sqlc.arg(id) AND project_id = sqlc.arg(project_id)
    FOR SHARE
)
SELECT id FROM locked
WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > clock_timestamp());
