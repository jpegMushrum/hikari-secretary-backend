ALTER TABLE santa_participants
    DROP CONSTRAINT santa_participants_wishes_check,
    ADD CONSTRAINT santa_participants_wishes_check CHECK (char_length(btrim(wishes)) <= 2000);
