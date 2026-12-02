-- +goose Up
-- M5 security state: quota reservations for outgoing sends and append-only
-- audit history.
--
-- send_attempts is deliberately independent of accounts/chats: it is a quota
-- ledger that must keep counting even if a chat row is removed. The unique
-- (account_id, idempotency_key) pair lets a retry bypass the volume limits,
-- because the connector deduplicates the actual send.

CREATE TABLE send_attempts (
    seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    account_id text NOT NULL,
    chat_id text NOT NULL,
    idempotency_key text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (account_id, idempotency_key)
);

CREATE INDEX send_attempts_chat_created_idx ON send_attempts (chat_id, created_at);
CREATE INDEX send_attempts_created_idx ON send_attempts (created_at);
CREATE INDEX send_attempts_account_idx ON send_attempts (account_id, created_at);

-- audit_log is append-only: UPDATE and DELETE raise an error. Test and
-- migration cleanup drop the table instead of deleting rows.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION audit_log_immutable()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'audit_log is append-only';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER audit_log_immutable
    BEFORE UPDATE OR DELETE ON audit_log
    FOR EACH ROW EXECUTE FUNCTION audit_log_immutable();

CREATE INDEX audit_log_tool_created_at_idx ON audit_log (tool, created_at);
CREATE INDEX audit_log_chat_created_at_idx ON audit_log (chat_id, created_at)
    WHERE chat_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS audit_log_chat_created_at_idx;
DROP INDEX IF EXISTS audit_log_tool_created_at_idx;
DROP TRIGGER IF EXISTS audit_log_immutable ON audit_log;
DROP FUNCTION IF EXISTS audit_log_immutable();
DROP TABLE IF EXISTS send_attempts;
