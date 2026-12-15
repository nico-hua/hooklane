-- 既有端点默认不限流。两列在同一语句内新增，重复执行保留已有配置。
ALTER TABLE endpoints
    ADD COLUMN IF NOT EXISTS rate_limit INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS rate_limit_burst INTEGER NOT NULL DEFAULT 0
        CONSTRAINT endpoints_rate_limit_check CHECK (
            (rate_limit = 0 AND rate_limit_burst = 0)
            OR (rate_limit BETWEEN 1 AND 10000 AND rate_limit_burst BETWEEN 1 AND 10000)
        );
