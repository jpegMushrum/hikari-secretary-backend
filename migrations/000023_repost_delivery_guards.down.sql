DROP TRIGGER cancelled_event_reposts ON events;
DROP TRIGGER cancelled_publication_reposts ON publications;
DROP TRIGGER original_delivery_reposts ON publication_deliveries;
DROP FUNCTION cancel_publication_reposts();
DROP FUNCTION update_reposts_after_original();
ALTER TABLE publication_reposts DROP COLUMN cancel_requested, DROP COLUMN request_payload, DROP COLUMN claimed_at;
