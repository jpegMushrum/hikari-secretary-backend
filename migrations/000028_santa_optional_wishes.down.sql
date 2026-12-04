-- Refuse rollback while empty wishes exist, preserving registrations and user input.
ALTER TABLE santa_participants
    DROP CONSTRAINT santa_participants_wishes_check,
    ADD CONSTRAINT santa_participants_wishes_check CHECK (char_length(btrim(wishes)) BETWEEN 1 AND 2000);
