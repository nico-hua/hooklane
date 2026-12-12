BEGIN;

-- 调度可以在发起尝试前中断，因此尝试序号与调度代次分别计数。
CREATE TABLE IF NOT EXISTS delivery_attempts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    delivery_id UUID NOT NULL REFERENCES event_deliveries(id),
    generation INTEGER NOT NULL CHECK (generation > 0),
    attempt_number INTEGER NOT NULL CHECK (attempt_number > 0),
    status TEXT NOT NULL DEFAULT 'processing'
        CHECK (status IN ('processing', 'succeeded', 'failed', 'unknown')),
    http_status_code INTEGER CHECK (http_status_code BETWEEN 100 AND 599),
    response_body TEXT,
    error_message TEXT,
    duration_ms BIGINT CHECK (duration_ms >= 0),
    started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    completed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT delivery_attempts_delivery_number_key UNIQUE (delivery_id, attempt_number),
    CONSTRAINT delivery_attempts_delivery_generation_key UNIQUE (delivery_id, generation),
    CONSTRAINT delivery_attempts_completion_check CHECK (
        (status = 'processing') = (completed_at IS NULL)
    ),
    CONSTRAINT delivery_attempts_success_check CHECK (
        status <> 'succeeded' OR (http_status_code IS NOT NULL AND http_status_code BETWEEN 200 AND 299)
    )
);

CREATE INDEX IF NOT EXISTS delivery_attempts_delivery_started_idx
    ON delivery_attempts (delivery_id, started_at DESC);

COMMIT;
