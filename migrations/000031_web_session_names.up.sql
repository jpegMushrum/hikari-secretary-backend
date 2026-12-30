-- Existing sessions only have a display name. Do not guess its word boundaries.
ALTER TABLE web_sessions
    ADD COLUMN first_name TEXT,
    ADD COLUMN last_name TEXT;
