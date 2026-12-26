-- 历史任务和未启用追踪的服务允许留空。原始事件的追踪上下文随调度代次传递。
ALTER TABLE outbox_events
    ADD COLUMN IF NOT EXISTS traceparent TEXT,
    ADD COLUMN IF NOT EXISTS tracestate TEXT;
