BEGIN;

CREATE TABLE IF NOT EXISTS subscriptions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    endpoint_id UUID NOT NULL REFERENCES endpoints(id),
    event_types TEXT[] NOT NULL CHECK (
        cardinality(event_types) > 0 AND array_ndims(event_types) = 1
        AND array_position(event_types, NULL) IS NULL
        AND (NOT ('*' = ANY(event_types)) OR cardinality(event_types) = 1)
    ),
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT subscriptions_endpoint_id_key UNIQUE (endpoint_id)
);

COMMIT;
