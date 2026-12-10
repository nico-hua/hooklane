-- name: CreateUser :one
INSERT INTO users (email, password_hash)
VALUES ($1, $2)
RETURNING id, email, created_at;

-- name: GetUserByEmail :one
SELECT id, password_hash FROM users WHERE email = $1;

-- name: GetPublicUserByID :one
SELECT id, email, created_at FROM users WHERE id = $1;

-- name: GetInviteeByEmail :one
SELECT id FROM users WHERE email = $1;
