-- 历史端点默认允许两条并行投递，重复升级保留已配置的上限。
ALTER TABLE endpoints
    ADD COLUMN IF NOT EXISTS max_concurrency INTEGER NOT NULL DEFAULT 2
        CONSTRAINT endpoints_max_concurrency_check CHECK (max_concurrency > 0);
