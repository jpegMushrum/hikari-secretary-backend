-- Stored announcement snapshots stay available to older backups. A snapshot
-- has no weekly schedule and cannot be converted into a personal preset.
CREATE TABLE event_schedule_templates (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner_telegram_id BIGINT NOT NULL CHECK (owner_telegram_id > 0),
    name TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 160),
    weekday SMALLINT NOT NULL CHECK (weekday BETWEEN 1 AND 7),
    start_time TEXT NOT NULL CHECK (start_time ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$'),
    end_time TEXT NOT NULL CHECK (end_time ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$' AND end_time <> start_time),
    revision BIGINT NOT NULL DEFAULT 1,
    request_key TEXT NOT NULL,
    initial_parameters JSONB NOT NULL,
    deleted BOOLEAN NOT NULL DEFAULT FALSE,
    UNIQUE (owner_telegram_id, request_key)
);

-- Stale clients can still submit an old template ID to the delete route.
-- Keep new IDs distinct from those previously displayed.
SELECT setval(pg_get_serial_sequence('event_schedule_templates', 'id'),
              GREATEST(0, (SELECT MAX(id) FROM event_templates),
                       pg_sequence_last_value(pg_get_serial_sequence('event_templates', 'id')::regclass)) + 1,
              false);
