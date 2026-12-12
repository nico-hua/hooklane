-- name: CreateOutboxEvents :execrows
INSERT INTO outbox_events (delivery_id)
SELECT unnest(sqlc.arg(delivery_ids)::uuid[]);
