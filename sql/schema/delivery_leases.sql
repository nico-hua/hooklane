BEGIN;

-- 新库和已有卷执行相同的增量脚本，已有投递与首代 Outbox 对齐。
ALTER TABLE event_deliveries
    ADD COLUMN IF NOT EXISTS generation INTEGER NOT NULL DEFAULT 1 CHECK (generation >= 1),
    ADD COLUMN IF NOT EXISTS lock_token UUID,
    ADD COLUMN IF NOT EXISTS locked_until TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS next_retry_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS event_deliveries_processing_idx
    ON event_deliveries (locked_until, id) WHERE status = 'processing';

CREATE INDEX IF NOT EXISTS event_deliveries_retry_scheduled_idx
    ON event_deliveries (next_retry_at, id) WHERE status = 'retry_scheduled';

COMMIT;
