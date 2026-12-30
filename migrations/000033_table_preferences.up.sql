CREATE TABLE table_preferences (
    person_id BIGINT NOT NULL REFERENCES people(id) ON DELETE CASCADE,
    table_id TEXT NOT NULL,
    preferences JSONB NOT NULL CHECK (jsonb_typeof(preferences) = 'object'),
    PRIMARY KEY (person_id, table_id)
);
