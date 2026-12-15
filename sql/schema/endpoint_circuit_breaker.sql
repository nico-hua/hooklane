-- 已有端点继续按原策略投递，重复执行升级保留已配置的开关。
ALTER TABLE endpoints
    ADD COLUMN IF NOT EXISTS circuit_breaker_enabled BOOLEAN NOT NULL DEFAULT FALSE;
