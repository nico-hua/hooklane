BEGIN;

CREATE TABLE IF NOT EXISTS event_deliveries (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    event_id UUID NOT NULL REFERENCES events(id),
    endpoint_id UUID NOT NULL REFERENCES endpoints(id),
    subscription_id UUID NOT NULL REFERENCES subscriptions(id),
    target_url TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (
        status IN ('pending', 'processing', 'retry_scheduled', 'succeeded', 'dead_letter')
    ),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT event_deliveries_event_subscription_key UNIQUE (event_id, subscription_id)
);

CREATE INDEX IF NOT EXISTS event_deliveries_endpoint_created_idx
    ON event_deliveries (endpoint_id, created_at DESC, id DESC);

-- 按事件分页时，同一批次的创建时间相同，使用 ID 稳定排序。
CREATE INDEX IF NOT EXISTS event_deliveries_event_created_idx
    ON event_deliveries (event_id, created_at DESC, id DESC);

COMMIT;
