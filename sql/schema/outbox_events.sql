BEGIN;

CREATE TABLE IF NOT EXISTS outbox_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    delivery_id UUID NOT NULL REFERENCES event_deliveries(id),
    generation INTEGER NOT NULL DEFAULT 1 CHECK (generation >= 1),
    status TEXT NOT NULL DEFAULT 'ready' CHECK (
        status IN ('ready', 'leased', 'published', 'closed')
    ),
    available_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    locked_until TIMESTAMPTZ,
    lock_token UUID,
    publish_attempts INTEGER NOT NULL DEFAULT 0 CHECK (publish_attempts >= 0),
    last_error TEXT,
    published_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT outbox_events_delivery_generation_key UNIQUE (delivery_id, generation)
);

CREATE INDEX IF NOT EXISTS outbox_events_ready_idx
    ON outbox_events (available_at, id) WHERE status = 'ready';

CREATE INDEX IF NOT EXISTS outbox_events_leased_idx
    ON outbox_events (locked_until, id) WHERE status = 'leased';

CREATE INDEX IF NOT EXISTS outbox_events_published_idx
    ON outbox_events (published_at, id) WHERE status = 'published';

-- 只补齐历史待投递记录的首代任务，重复执行时保留已有任务的发布进度。
INSERT INTO outbox_events (delivery_id, generation)
SELECT d.id, 1
FROM event_deliveries AS d
WHERE d.status = 'pending'
  AND NOT EXISTS (
      SELECT 1 FROM outbox_events AS o WHERE o.delivery_id = d.id AND o.generation = 1
  )
ON CONFLICT (delivery_id, generation) DO NOTHING;

COMMIT;
