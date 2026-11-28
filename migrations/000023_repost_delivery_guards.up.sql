-- A worker receiving an ambiguous acknowledgement leaves the final decision to the administrator.
ALTER TABLE publications ALTER COLUMN delivery_mode SET DEFAULT 'forward';
ALTER TABLE publication_reposts ADD COLUMN IF NOT EXISTS claimed_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS request_payload JSONB,
    ADD COLUMN IF NOT EXISTS cancel_requested BOOLEAN NOT NULL DEFAULT FALSE;

-- Previous bots only added registration to a Rich Message button. Its presence
-- after forwarding cannot be established from the single ID kept at that time.
UPDATE publication_deliveries d SET message_ids=NULL FROM publications p
WHERE p.id=d.publication_id AND p.rich_message IS NOT NULL
    AND EXISTS (SELECT 1 FROM event_publication_references er WHERE er.external_publication_id=p.id::text);

UPDATE publication_reposts r SET status='needs_decision',last_error='Идентификаторы сообщений оригинала недоступны'
FROM publication_deliveries d WHERE d.id=r.source_delivery_id AND d.status='sent'
    AND COALESCE(cardinality(d.message_ids),0)=0 AND r.status IN ('pending','retry');

UPDATE publication_reposts r SET status=CASE WHEN r.status='publishing' THEN r.status ELSE 'cancelled' END,
    cancel_requested=true,last_error='Отправка отменена'
FROM publication_deliveries d JOIN publications p ON p.id=d.publication_id
WHERE r.source_delivery_id=d.id AND r.status IN ('pending','retry','publishing','needs_decision')
    AND (p.status='cancelled' OR EXISTS (SELECT 1 FROM event_publication_references ref JOIN events e ON e.id=ref.event_id
        WHERE ref.external_publication_id=p.id::text AND e.status='cancelled'));

CREATE OR REPLACE FUNCTION update_reposts_after_original() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status = 'sent' THEN
        UPDATE publication_reposts SET status='needs_decision',last_error='Идентификаторы сообщений оригинала недоступны'
        WHERE source_delivery_id=NEW.id AND status='pending' AND COALESCE(cardinality(NEW.message_ids),0)=0;
        UPDATE publication_reposts SET status='needs_decision',last_error='Оригинал опубликован позже запланированной пересылки'
        WHERE source_delivery_id=NEW.id AND status='pending' AND scheduled_at < NEW.published_at;
    ELSIF NEW.status = 'failed' THEN
        UPDATE publication_reposts SET status='needs_decision',last_error='Не удалось опубликовать оригинал'
        WHERE source_delivery_id=NEW.id AND status IN ('pending','retry');
    END IF;
    RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS original_delivery_reposts ON publication_deliveries;
CREATE TRIGGER original_delivery_reposts AFTER UPDATE OF status ON publication_deliveries
    FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status) EXECUTE FUNCTION update_reposts_after_original();

CREATE OR REPLACE FUNCTION cancel_publication_reposts() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_TABLE_NAME='events' THEN
        PERFORM d.id FROM publication_deliveries d JOIN event_publication_references ref ON ref.external_publication_id=d.publication_id::text WHERE ref.event_id=NEW.id ORDER BY d.id FOR UPDATE OF d;
        UPDATE publication_reposts r SET status='cancelled',last_error='Встреча отменена'
        FROM publication_deliveries d JOIN event_publication_references ref ON ref.external_publication_id=d.publication_id::text
        WHERE ref.event_id=NEW.id AND r.source_delivery_id=d.id AND r.status IN ('pending','retry','needs_decision');
        UPDATE publication_reposts r SET cancel_requested=true FROM publication_deliveries d JOIN event_publication_references ref ON ref.external_publication_id=d.publication_id::text WHERE ref.event_id=NEW.id AND r.source_delivery_id=d.id AND r.status='publishing';
    ELSE
        PERFORM id FROM publication_deliveries WHERE publication_id=NEW.id ORDER BY id FOR UPDATE;
        UPDATE publication_reposts r SET status='cancelled',last_error='Публикация отменена'
        FROM publication_deliveries d WHERE d.publication_id=NEW.id AND r.source_delivery_id=d.id
          AND r.status IN ('pending','retry','needs_decision');
        UPDATE publication_reposts r SET cancel_requested=true FROM publication_deliveries d WHERE d.publication_id=NEW.id AND r.source_delivery_id=d.id AND r.status='publishing';
    END IF;
    RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS cancelled_event_reposts ON events;
CREATE TRIGGER cancelled_event_reposts AFTER UPDATE OF status ON events
    FOR EACH ROW WHEN (NEW.status='cancelled' AND OLD.status IS DISTINCT FROM NEW.status) EXECUTE FUNCTION cancel_publication_reposts();
DROP TRIGGER IF EXISTS cancelled_publication_reposts ON publications;
CREATE TRIGGER cancelled_publication_reposts AFTER UPDATE OF status ON publications
    FOR EACH ROW WHEN (NEW.status='cancelled' AND OLD.status IS DISTINCT FROM NEW.status) EXECUTE FUNCTION cancel_publication_reposts();
