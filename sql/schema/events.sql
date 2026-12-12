BEGIN;

CREATE TABLE IF NOT EXISTS events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id UUID NOT NULL REFERENCES projects(id),
    event_type TEXT NOT NULL CHECK (
        char_length(event_type) BETWEEN 1 AND 100 AND strpos(event_type, '*') = 0
        AND event_type = btrim(event_type,
            U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003' ||
            U&'\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000')
    ),
    data JSONB NOT NULL CHECK (jsonb_typeof(data) = 'object'),
    idempotency_key TEXT NOT NULL CHECK (char_length(idempotency_key) BETWEEN 1 AND 255),
    request_hash TEXT NOT NULL CHECK (request_hash ~ '^[0-9a-f]{64}$'),
    matched_count INTEGER NOT NULL DEFAULT 0 CHECK (matched_count >= 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    routed_at TIMESTAMPTZ,
    CONSTRAINT events_project_idempotency_key UNIQUE (project_id, idempotency_key)
);

CREATE INDEX IF NOT EXISTS events_project_created_idx
    ON events (project_id, created_at DESC, id DESC);

-- 保留接入时的原始业务内容，路由结果可以在创建事务内单独回填。
CREATE OR REPLACE FUNCTION protect_event_content() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.event_type IS DISTINCT FROM OLD.event_type OR NEW.data IS DISTINCT FROM OLD.data THEN
        RAISE EXCEPTION '事件类型和数据不可修改' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;

CREATE OR REPLACE TRIGGER events_immutable_content
    BEFORE UPDATE OF event_type, data ON events
    FOR EACH ROW EXECUTE FUNCTION protect_event_content();

COMMIT;
