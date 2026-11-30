-- +goose Up
-- M2 Telegram connector state. The session and auth keys are encrypted by the
-- application before they reach Postgres; the outbox is the connector-local
-- durable queue consumed by the gateway ingester in M4.

CREATE TABLE telegram_sessions (
    account_id text PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
    key_id text NOT NULL,
    nonce bytea NOT NULL CHECK (octet_length(nonce) = 12),
    ciphertext bytea NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE telegram_update_states (
    account_id text NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    user_id bigint NOT NULL,
    pts integer NOT NULL DEFAULT 0,
    qts integer NOT NULL DEFAULT 0,
    date integer NOT NULL DEFAULT 0,
    seq integer NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, user_id)
);

CREATE TABLE telegram_channels (
    account_id text NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    user_id bigint NOT NULL,
    channel_id bigint NOT NULL,
    pts integer NOT NULL DEFAULT 0,
    PRIMARY KEY (account_id, user_id, channel_id)
);

CREATE TABLE telegram_access_hashes (
    account_id text NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    user_id bigint NOT NULL,
    kind text NOT NULL CHECK (kind IN ('channel', 'user')),
    target_id bigint NOT NULL,
    access_hash bigint NOT NULL,
    PRIMARY KEY (account_id, user_id, kind, target_id)
);

CREATE TABLE telegram_peers (
    account_id text NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    prefix text NOT NULL CHECK (prefix IN ('users_', 'chats_', 'channel_')),
    peer_id bigint NOT NULL,
    access_hash bigint NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, prefix, peer_id)
);

CREATE TABLE telegram_peer_phones (
    account_id text NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    phone text NOT NULL,
    prefix text NOT NULL,
    peer_id bigint NOT NULL,
    access_hash bigint NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, phone)
);

CREATE TABLE telegram_peer_meta (
    account_id text PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
    contacts_hash bigint NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE connector_outbox (
    seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    account_id text NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    event_type text NOT NULL CHECK (event_type IN (
        'message.new', 'message.edited', 'message.deleted',
        'receipt', 'chat.updated', 'account.status'
    )),
    payload bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX connector_outbox_account_seq_idx
    ON connector_outbox (account_id, seq);

CREATE TABLE connector_event_cursors (
    account_id text PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
    acked_seq bigint NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE connector_send_results (
    account_id text NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    idempotency_key text NOT NULL,
    message_id text NOT NULL,
    native_id text NOT NULL DEFAULT '',
    sent_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (account_id, idempotency_key)
);

CREATE INDEX connector_send_results_expires_at_idx
    ON connector_send_results (expires_at);

-- +goose Down
DROP TABLE IF EXISTS connector_send_results;
DROP TABLE IF EXISTS connector_event_cursors;
DROP TABLE IF EXISTS connector_outbox;
DROP TABLE IF EXISTS telegram_peer_meta;
DROP TABLE IF EXISTS telegram_peer_phones;
DROP TABLE IF EXISTS telegram_peers;
DROP TABLE IF EXISTS telegram_access_hashes;
DROP TABLE IF EXISTS telegram_channels;
DROP TABLE IF EXISTS telegram_update_states;
DROP TABLE IF EXISTS telegram_sessions;
