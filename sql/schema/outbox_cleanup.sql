-- 仅索引已关闭的调度记录。已有卷可在线建索引，需在事务块外单独执行。
CREATE INDEX CONCURRENTLY IF NOT EXISTS outbox_events_closed_idx
    ON outbox_events (updated_at, id) WHERE status = 'closed';
