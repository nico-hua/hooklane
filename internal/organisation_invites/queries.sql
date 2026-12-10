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
