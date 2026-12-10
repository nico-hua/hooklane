-- name: CreateOrganisation :one
INSERT INTO organisations (name, owner_id) VALUES ($1, $2)
ON CONFLICT (owner_id) DO NOTHING
RETURNING id, name;

-- name: ListOrganisations :many
SELECT o.id, o.name, m.role_type
FROM organisation_members AS m
JOIN organisations AS o ON o.id = m.organisation_id
WHERE m.user_id = $1
ORDER BY m.joined_at, m.organisation_id;

-- name: LockVisibleOrganisation :one
SELECT o.owner_id
FROM organisations AS o
JOIN organisation_members AS m ON m.organisation_id = o.id
WHERE o.id = $1 AND m.user_id = $2
FOR NO KEY UPDATE OF o;
