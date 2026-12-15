CREATE TABLE IF NOT EXISTS endpoint_secrets (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    endpoint_id UUID NOT NULL UNIQUE REFERENCES endpoints(id),
    secret_ciphertext BYTEA NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- 为投递的复合外键提供引用目标，防止绑定其他端点的密钥。
    UNIQUE (endpoint_id, id)
);

-- 历史投递保留 NULL，即使其端点日后启用签名也不回填。
ALTER TABLE event_deliveries ADD COLUMN IF NOT EXISTS signing_secret_id UUID;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'event_deliveries'::regclass
          AND conname = 'event_deliveries_endpoint_secret_fkey'
    ) THEN
        ALTER TABLE event_deliveries ADD CONSTRAINT event_deliveries_endpoint_secret_fkey
            FOREIGN KEY (endpoint_id, signing_secret_id) REFERENCES endpoint_secrets(endpoint_id, id);
    END IF;
END $$;
