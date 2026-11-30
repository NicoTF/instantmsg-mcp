-- +goose Up
-- Static API tokens for the M1 gateway. Only a SHA-256 hash of the secret is
-- stored; the plaintext token is printed once by `msgmcp token create`.

CREATE TABLE api_tokens (
    id text PRIMARY KEY,
    name text NOT NULL DEFAULT '',
    secret_hash text NOT NULL,
    scopes text[] NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    CHECK (cardinality(scopes) > 0)
);

CREATE INDEX api_tokens_expires_at_idx
    ON api_tokens (expires_at) WHERE revoked_at IS NULL;

-- +goose Down
DROP TABLE IF EXISTS api_tokens;
