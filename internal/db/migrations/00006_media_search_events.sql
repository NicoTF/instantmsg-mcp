-- +goose Up
-- M4 read model: full-text message search, trigram contact search and
-- idempotent gateway event ingestion.
--
-- The gateway ingester writes the messages and events produced by the
-- connectors. events.source_seq is the connector-local outbox sequence, which
-- makes replayed events (crash between commit and AckEvents) a no-op.

CREATE EXTENSION IF NOT EXISTS pg_trgm;

ALTER TABLE messages
    ADD COLUMN search_simple tsvector
        GENERATED ALWAYS AS (to_tsvector('simple', coalesce(text, ''))) STORED,
    ADD COLUMN search_italian tsvector
        GENERATED ALWAYS AS (to_tsvector('italian', coalesce(text, ''))) STORED;

CREATE INDEX messages_search_simple_idx ON messages USING gin (search_simple);
CREATE INDEX messages_search_italian_idx ON messages USING gin (search_italian);

ALTER TABLE events ADD COLUMN source_seq bigint;

-- Existing events have no source sequence. The partial index keeps them valid
-- while making connector-sourced events idempotent.
CREATE UNIQUE INDEX events_account_source_seq_idx
    ON events (account_id, source_seq)
    WHERE source_seq IS NOT NULL;

CREATE INDEX events_created_at_idx ON events (created_at);

CREATE TABLE contacts (
    id text PRIMARY KEY,
    account_id text NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    display_name text NOT NULL DEFAULT '',
    phone text NOT NULL DEFAULT '',
    username text NOT NULL DEFAULT '',
    is_saved boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX contacts_account_name_trgm_idx
    ON contacts USING gin (display_name gin_trgm_ops);
CREATE INDEX contacts_account_phone_trgm_idx
    ON contacts USING gin (phone gin_trgm_ops);
CREATE INDEX contacts_account_username_trgm_idx
    ON contacts USING gin (username gin_trgm_ops);

CREATE TRIGGER contacts_set_updated_at
    BEFORE UPDATE ON contacts
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose Down
DROP TRIGGER IF EXISTS contacts_set_updated_at ON contacts;
DROP TABLE IF EXISTS contacts;
DROP INDEX IF EXISTS events_created_at_idx;
DROP INDEX IF EXISTS events_account_source_seq_idx;
ALTER TABLE events DROP COLUMN IF EXISTS source_seq;
DROP INDEX IF EXISTS messages_search_italian_idx;
DROP INDEX IF EXISTS messages_search_simple_idx;
ALTER TABLE messages
    DROP COLUMN IF EXISTS search_italian,
    DROP COLUMN IF EXISTS search_simple;
