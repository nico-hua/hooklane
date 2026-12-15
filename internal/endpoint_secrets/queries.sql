-- name: CreateEndpointSecret :execrows
INSERT INTO endpoint_secrets (endpoint_id, secret_ciphertext)
VALUES ($1, $2)
ON CONFLICT (endpoint_id) DO NOTHING;

-- name: GetEndpointSecret :one
SELECT secret_ciphertext FROM endpoint_secrets
WHERE endpoint_id = $1 AND id = $2;
