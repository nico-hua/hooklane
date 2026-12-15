-- 只统计已安排的业务重试，已有投递不追溯计数，也不重新打开历史终态。
ALTER TABLE event_deliveries
    ADD COLUMN IF NOT EXISTS retry_count INTEGER NOT NULL DEFAULT 0 CHECK (retry_count >= 0);
