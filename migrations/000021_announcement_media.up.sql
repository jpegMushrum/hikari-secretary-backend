CREATE TABLE announcement_media_objects (
    id text PRIMARY KEY CHECK (id ~ '^[0-9a-f]{32}[.](png|jpg)$'),
    object_key text NOT NULL UNIQUE CHECK (object_key ~ '^[0-9a-f]{64}$'),
    byte_size integer NOT NULL CHECK (byte_size BETWEEN 1 AND 10485760),
    content_type text NOT NULL CHECK (content_type IN ('image/jpeg', 'image/png'))
);
