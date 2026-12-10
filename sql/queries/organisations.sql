-- name: CreateOrganisation :one
INSERT INTO organisations (name, owner_id) VALUES ($1, $2)
ON CONFLICT (owner_id) DO NOTHING
RETURNING id, name;

-- name: AddOrganisationMember :exec
INSERT INTO organisation_members (organisation_id, user_id, role_type)
VALUES ($1, $2, $3);

-- name: ListOrganisations :many
SELECT o.id, o.name, m.role_type
FROM organisation_members AS m
JOIN organisations AS o ON o.id = m.organisation_id
WHERE m.user_id = $1
ORDER BY m.joined_at, m.organisation_id;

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

-- name: LockVisibleOrganisation :one
SELECT o.owner_id
FROM organisations AS o
JOIN organisation_members AS m ON m.organisation_id = o.id
WHERE o.id = $1 AND m.user_id = $2
FOR NO KEY UPDATE OF o;

-- name: GetInviteeByEmail :one
SELECT id FROM users WHERE email = $1;

-- name: IsOrganisationMember :one
SELECT EXISTS(
    SELECT 1 FROM organisation_members WHERE organisation_id = $1 AND user_id = $2
);

-- name: LockPendingInvite :one
SELECT id FROM organisation_invites
WHERE organisation_id = $1 AND invitee_id = $2 AND status = 'pending'
FOR UPDATE;

-- name: ExpirePendingInvite :execrows
UPDATE organisation_invites SET status = 'expired'
WHERE id = $1 AND status = 'pending' AND expires_at <= statement_timestamp();

-- name: CreateOrganisationInvite :one
INSERT INTO organisation_invites (organisation_id, inviter_id, invitee_id)
VALUES ($1, $2, $3)
ON CONFLICT (organisation_id, invitee_id) WHERE status = 'pending' DO NOTHING
RETURNING id;

-- name: ListPendingInvites :many
SELECT i.id, o.name AS organisation_name, u.email AS inviter_email, i.created_at, i.expires_at
FROM organisation_invites AS i
JOIN organisations AS o ON o.id = i.organisation_id
JOIN users AS u ON u.id = i.inviter_id
WHERE i.invitee_id = $1 AND i.status = 'pending' AND i.expires_at > statement_timestamp()
ORDER BY i.created_at DESC, i.id DESC;

-- name: LockReceivedInvite :one
SELECT organisation_id, status FROM organisation_invites
WHERE id = $1 AND invitee_id = $2
FOR UPDATE;

-- name: ResolveReceivedInvite :one
UPDATE organisation_invites
SET status = CASE WHEN expires_at <= statement_timestamp() THEN 'expired' ELSE sqlc.arg(decision)::text END,
    responded_at = CASE WHEN expires_at <= statement_timestamp() THEN NULL ELSE statement_timestamp() END
WHERE id = sqlc.arg(id) AND invitee_id = sqlc.arg(invitee_id) AND status = 'pending'
RETURNING status;
