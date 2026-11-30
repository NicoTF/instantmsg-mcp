-- +goose Up
-- Initial msgmcp schema: accounts, chats, messages, events and audit log.
-- Message payloads are untrusted platform data: never log or replay them as
-- instructions.

CREATE TABLE accounts (
    id text PRIMARY KEY,
    connector text NOT NULL,
    display_name text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'offline'
        CHECK (status IN ('connected', 'pairing', 'logged_out', 'banned', 'offline')),
    capabilities jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE chats (
    id text PRIMARY KEY,
    account_id text NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('direct', 'group', 'channel')),
    title text NOT NULL DEFAULT '',
    unread integer NOT NULL DEFAULT 0 CHECK (unread >= 0),
    last_message_at timestamptz,
    muted boolean NOT NULL DEFAULT false,
    archived boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX chats_account_last_message_idx
    ON chats (account_id, last_message_at DESC NULLS LAST);

CREATE TABLE messages (
    id text PRIMARY KEY,
    chat_id text NOT NULL REFERENCES chats (id) ON DELETE CASCADE,
    account_id text NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    native_id text NOT NULL,
    sender_id text,
    ts timestamptz NOT NULL,
    direction text NOT NULL CHECK (direction IN ('incoming', 'outgoing')),
    kind text NOT NULL CHECK (kind IN (
        'text', 'image', 'audio', 'video', 'document', 'sticker',
        'location', 'contact', 'reaction', 'poll', 'system'
    )),
    text text,
    reply_to_id text,
    media_ref text,
    edited_at timestamptz,
    deleted boolean NOT NULL DEFAULT false,
    raw jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    -- Platform-native idempotency key used by the ingester.
    UNIQUE (account_id, native_id)
);

CREATE INDEX messages_chat_ts_idx ON messages (chat_id, ts DESC, id);

CREATE TABLE events (
    seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    account_id text NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    type text NOT NULL CHECK (type IN (
        'message.new', 'message.edited', 'message.deleted',
        'receipt', 'chat.updated', 'account.status'
    )),
    payload jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX events_account_seq_idx ON events (account_id, seq);

-- audit_log is append-only. UPDATE/DELETE revocation and content-free logging
-- of arguments arrive with the production security milestone (M5).
CREATE TABLE audit_log (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    created_at timestamptz NOT NULL DEFAULT now(),
    token_id text,
    tool text NOT NULL,
    args_hash text,
    args_preview jsonb,
    account_id text,
    chat_id text,
    outcome text NOT NULL CHECK (outcome IN ('allowed', 'denied', 'error')),
    error_code text,
    trace_id text
);

CREATE INDEX audit_log_created_at_idx ON audit_log (created_at);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION set_updated_at()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.updated_at = now();
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER accounts_set_updated_at
    BEFORE UPDATE ON accounts
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TRIGGER chats_set_updated_at
    BEFORE UPDATE ON chats
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose Down
DROP TABLE IF EXISTS audit_log;
DROP TABLE IF EXISTS events;
DROP TABLE IF EXISTS messages;
DROP TABLE IF EXISTS chats;
DROP TABLE IF EXISTS accounts;
DROP FUNCTION IF EXISTS set_updated_at();
