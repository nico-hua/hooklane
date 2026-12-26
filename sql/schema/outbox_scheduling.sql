-- 组织归属由投递链路确定，队列消息不携带租户标识。先补历史任务，再设置非空约束。
BEGIN;

ALTER TABLE outbox_events
    ADD COLUMN IF NOT EXISTS organisation_id UUID REFERENCES organisations(id);

UPDATE outbox_events AS o
SET organisation_id = p.organisation_id
FROM event_deliveries AS d
JOIN events AS e ON e.id = d.event_id
JOIN projects AS p ON p.id = e.project_id
WHERE o.delivery_id = d.id AND o.organisation_id IS NULL;

ALTER TABLE outbox_events ALTER COLUMN organisation_id SET NOT NULL;

-- 兼容升级期间仍只写 delivery_id 的旧程序和历史回填脚本，新版批量写入直接提供组织。
CREATE OR REPLACE FUNCTION fill_outbox_organisation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    SELECT p.organisation_id INTO NEW.organisation_id
    FROM event_deliveries AS d
    JOIN events AS e ON e.id = d.event_id
    JOIN projects AS p ON p.id = e.project_id
    WHERE d.id = NEW.delivery_id;
    RETURN NEW;
END;
$$;

CREATE OR REPLACE TRIGGER outbox_fill_organisation
    BEFORE INSERT ON outbox_events FOR EACH ROW
    WHEN (NEW.organisation_id IS NULL)
    EXECUTE FUNCTION fill_outbox_organisation();

-- 统一索引待发布任务和未确认的租约，支持在指定组织内按到期时间、ID 取首条。
CREATE INDEX IF NOT EXISTS outbox_events_organisation_due_idx
    ON outbox_events (organisation_id,
        (CASE WHEN status = 'ready' THEN available_at ELSE locked_until END), id)
    WHERE status IN ('ready', 'leased');

COMMIT;
