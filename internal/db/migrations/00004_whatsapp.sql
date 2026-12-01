-- +goose Up
-- M3 WhatsApp connector state. The whatsmeow session tables live in the
-- dedicated wa_store schema and are managed by the library itself; the tables
-- below are the connector-local mirror that serves read tools, because
-- WhatsApp has no chat-list or history API. Message payloads are untrusted
-- platform data: they are persisted, never logged.

CREATE SCHEMA IF NOT EXISTS wa_store;

CREATE TABLE whatsapp_chats (
    account_id text NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    chat_id text NOT NULL,
    native_jid text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('direct', 'group', 'channel')),
    title text NOT NULL DEFAULT '',
    unread integer NOT NULL DEFAULT 0 CHECK (unread >= 0),
    last_message_at timestamptz,
    muted boolean NOT NULL DEFAULT false,
    archived boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, chat_id),
    UNIQUE (account_id, native_jid)
);

CREATE INDEX whatsapp_chats_order_idx
    ON whatsapp_chats (account_id, last_message_at DESC NULLS LAST, chat_id DESC);

CREATE TABLE whatsapp_chat_aliases (
    account_id text NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    alias_jid text NOT NULL,
    chat_id text NOT NULL,
    PRIMARY KEY (account_id, alias_jid),
    FOREIGN KEY (account_id, chat_id)
        REFERENCES whatsapp_chats (account_id, chat_id) ON DELETE CASCADE
);

CREATE TABLE whatsapp_messages (
    account_id text NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    chat_id text NOT NULL,
    message_id text NOT NULL,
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
    media_ref jsonb,
    payload bytea,
    edited_at timestamptz,
    deleted boolean NOT NULL DEFAULT false,
    raw jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, message_id),
    UNIQUE (account_id, chat_id, native_id),
    FOREIGN KEY (account_id, chat_id)
        REFERENCES whatsapp_chats (account_id, chat_id) ON DELETE CASCADE
);

CREATE INDEX whatsapp_messages_chat_ts_idx
    ON whatsapp_messages (account_id, chat_id, ts DESC, message_id DESC);

-- +goose Down
DROP TABLE IF EXISTS whatsapp_messages;
DROP TABLE IF EXISTS whatsapp_chat_aliases;
DROP TABLE IF EXISTS whatsapp_chats;
-- The whatsmeow session tables are owned by the library and live in this
-- schema; dropping it also cleans them up on rollback.
DROP SCHEMA IF EXISTS wa_store CASCADE;
