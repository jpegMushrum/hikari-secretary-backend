-- Legacy administrators may never have opened the bot, so there is no
-- foreign key to telegram_identities. New grants require a known identity.
CREATE TABLE administrators (
    telegram_user_id BIGINT PRIMARY KEY CHECK (telegram_user_id > 0),
    granted_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- A separate marker survives removal of the last administrator.
CREATE TABLE administrator_bootstrap (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    imported_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
