CREATE TABLE web_login_attempts (
    binding_hash BYTEA PRIMARY KEY,
    nonce TEXT NOT NULL,
    return_to TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL DEFAULT (now() + interval '10 minutes')
);
CREATE INDEX web_login_attempts_expiry ON web_login_attempts (expires_at);

CREATE TABLE web_sessions (
    token_hash BYTEA PRIMARY KEY,
    csrf_hash BYTEA NOT NULL,
    telegram_user_id BIGINT NOT NULL REFERENCES telegram_identities(telegram_user_id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL DEFAULT (now() + interval '720 hours')
);
CREATE INDEX web_sessions_expiry ON web_sessions (expires_at);
CREATE INDEX web_sessions_identity ON web_sessions (telegram_user_id);
