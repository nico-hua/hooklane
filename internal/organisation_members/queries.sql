-- name: AddOrganisationMember :exec
INSERT INTO organisation_members (organisation_id, user_id, role_type)
VALUES ($1, $2, $3);

-- name: ListOrganisationMembers :many
SELECT m.user_id, u.email, m.role_type
FROM organisation_members AS viewer
JOIN organisation_members AS m ON m.organisation_id = viewer.organisation_id
JOIN users AS u ON u.id = m.user_id
WHERE viewer.organisation_id = sqlc.arg(organisation_id) AND viewer.user_id = sqlc.arg(viewer_id)
ORDER BY (m.role_type = 'owner') DESC, u.email, m.user_id;

-- name: RemoveOrganisationMember :execrows
DELETE FROM organisation_members AS m
USING organisations AS o
WHERE o.id = sqlc.arg(organisation_id) AND o.owner_id = sqlc.arg(owner_id)
  AND m.organisation_id = o.id AND m.user_id = sqlc.arg(target_id)
  AND m.role_type = 'member' AND m.user_id <> o.owner_id;

-- name: IsOrganisationMember :one
SELECT EXISTS(
    SELECT 1 FROM organisation_members WHERE organisation_id = $1 AND user_id = $2
);
