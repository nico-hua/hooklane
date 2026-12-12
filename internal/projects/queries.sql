-- name: LockProjectMemberRole :one
SELECT m.role_type FROM organisation_members AS m
WHERE m.organisation_id = sqlc.arg(organisation_id) AND m.user_id = sqlc.arg(user_id)
  AND (sqlc.narg(project_id)::uuid IS NULL OR EXISTS (
      SELECT 1 FROM projects AS p WHERE p.organisation_id = m.organisation_id AND p.id = sqlc.narg(project_id)
  ))
FOR SHARE OF m;

-- name: CreateProject :one
INSERT INTO projects (organisation_id, name)
VALUES ($1, $2)
RETURNING id, organisation_id, name, created_at, updated_at;

-- name: CountProjects :one
SELECT count(*) FROM projects
WHERE organisation_id = $1;

-- name: ListProjects :many
SELECT id, organisation_id, name, created_at, updated_at FROM projects
WHERE organisation_id = $1
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::bigint;

-- name: GetVisibleProject :one
SELECT p.id, p.organisation_id, p.name, p.created_at, p.updated_at
FROM projects AS p
JOIN organisation_members AS m ON m.organisation_id = p.organisation_id
WHERE p.organisation_id = $1 AND p.id = $2 AND m.user_id = $3;

-- name: RenameProject :one
UPDATE projects
SET name = sqlc.arg(name), updated_at = clock_timestamp()
WHERE organisation_id = sqlc.arg(organisation_id) AND id = sqlc.arg(id)
RETURNING id, organisation_id, name, created_at, updated_at;
