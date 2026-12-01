// Package persistence contains the Postgres-backed state shared by every
// connector: the durable event outbox, send idempotency results and the account
// row helpers. Platform-specific data stays in the connector packages.
package persistence

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"google.golang.org/protobuf/proto"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const outboxPollInterval = 500 * time.Millisecond

// Execer is the subset of pgx used by account helpers. Both *pgxpool.Pool and
// pgx.Tx implement it.
type Execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// Querier is the subset of pgx used by the outbox. Both *pgxpool.Pool and
// pgx.Tx implement it.
type Querier interface {
	Execer
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Outbox is the durable connector-local event queue.
type Outbox struct {
	pool      *pgxpool.Pool
	accountID string
}

// NewOutbox returns the outbox of one connector account.
func NewOutbox(pool *pgxpool.Pool, accountID string) *Outbox {
	return &Outbox{pool: pool, accountID: accountID}
}

// Append stores one event and assigns its sequence number.
func (o *Outbox) Append(ctx context.Context, event *connectorv1.Event) error {
	return o.AppendWith(ctx, o.pool, event)
}

// AppendWith stores one event inside the caller's transaction and assigns its
// sequence number.
func (o *Outbox) AppendWith(ctx context.Context, querier Querier, event *connectorv1.Event) error {
	if event == nil {
		return errors.New("append connector event: nil event")
	}
	eventType := EventTypeName(event.GetType())
	if eventType == "" {
		return fmt.Errorf("append connector event: unsupported event type %s", event.GetType())
	}
	payload, err := proto.Marshal(event)
	if err != nil {
		return fmt.Errorf("marshal connector event: %w", err)
	}
	var seq int64
	err = querier.QueryRow(ctx, `
		INSERT INTO connector_outbox (account_id, event_type, payload)
		VALUES ($1, $2, $3)
		RETURNING seq`, o.accountID, eventType, payload).Scan(&seq)
	if err != nil {
		return fmt.Errorf("append connector event: %w", err)
	}
	event.Seq = uint64(seq) //nolint:gosec // identity sequences are positive
	return nil
}

// Stream delivers events from fromSeq (inclusive) in order until ctx is done.
// It polls for new events after the existing rows are exhausted.
func (o *Outbox) Stream(ctx context.Context, fromSeq uint64, maxBatch int, send func(*connectorv1.Event) error) error {
	if maxBatch <= 0 {
		maxBatch = 100
	}
	if maxBatch > 1000 {
		maxBatch = 1000
	}
	if fromSeq > math.MaxInt64 {
		return fmt.Errorf("stream connector events: sequence out of range")
	}
	ticker := time.NewTicker(outboxPollInterval)
	defer ticker.Stop()

	for {
		events, err := o.list(ctx, fromSeq, maxBatch)
		if err != nil {
			return err
		}
		for _, event := range events {
			if err := send(event); err != nil {
				return err
			}
			if event.GetSeq() >= fromSeq {
				fromSeq = event.GetSeq() + 1
			}
		}
		if len(events) == maxBatch {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (o *Outbox) list(ctx context.Context, fromSeq uint64, maxBatch int) ([]*connectorv1.Event, error) {
	rows, err := o.pool.Query(ctx, `
		SELECT seq, payload FROM connector_outbox
		WHERE account_id = $1 AND seq >= $2
		ORDER BY seq
		LIMIT $3`, o.accountID, int64(fromSeq), maxBatch) //nolint:gosec // range checked by Stream
	if err != nil {
		return nil, fmt.Errorf("list connector events: %w", err)
	}
	defer rows.Close()

	events := make([]*connectorv1.Event, 0, maxBatch)
	for rows.Next() {
		var seq int64
		var payload []byte
		if err := rows.Scan(&seq, &payload); err != nil {
			return nil, fmt.Errorf("scan connector event: %w", err)
		}
		event := &connectorv1.Event{}
		if err := proto.Unmarshal(payload, event); err != nil {
			return nil, fmt.Errorf("decode connector event: %w", err)
		}
		event.Seq = uint64(seq) //nolint:gosec // identity sequences are positive
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate connector events: %w", err)
	}
	return events, nil
}

// Ack confirms that events up to upToSeq were durably ingested. Acked rows are
// deleted; the cursor is monotonic so an out-of-order ack cannot rewind it.
func (o *Outbox) Ack(ctx context.Context, upToSeq uint64) error {
	if upToSeq > math.MaxInt64 {
		return fmt.Errorf("ack connector events: sequence out of range")
	}
	tx, err := o.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("ack connector events: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		INSERT INTO connector_event_cursors (account_id, acked_seq)
		VALUES ($1, $2)
		ON CONFLICT (account_id) DO UPDATE
		SET acked_seq = GREATEST(connector_event_cursors.acked_seq, EXCLUDED.acked_seq),
		    updated_at = now()`, o.accountID, int64(upToSeq)); err != nil { //nolint:gosec // range checked
		return fmt.Errorf("ack connector events: update cursor: %w", err)
	}
	if upToSeq > 0 {
		if _, err := tx.Exec(ctx, `
			DELETE FROM connector_outbox WHERE account_id = $1 AND seq <= $2`,
			o.accountID, int64(upToSeq)); err != nil { //nolint:gosec // range checked
			return fmt.Errorf("ack connector events: delete rows: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("ack connector events: commit: %w", err)
	}
	return nil
}

// AckedSeq returns the persisted ack cursor.
func (o *Outbox) AckedSeq(ctx context.Context) (uint64, error) {
	var seq int64
	err := o.pool.QueryRow(ctx, `
		SELECT acked_seq FROM connector_event_cursors WHERE account_id = $1`, o.accountID).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("get connector ack cursor: %w", err)
	}
	return uint64(seq), nil //nolint:gosec // ack cursors are positive
}

// EventTypeName maps a protobuf event type to the database event_type value.
func EventTypeName(value connectorv1.EventType) string {
	switch value {
	case connectorv1.EventType_EVENT_TYPE_MESSAGE_NEW:
		return "message.new"
	case connectorv1.EventType_EVENT_TYPE_MESSAGE_EDITED:
		return "message.edited"
	case connectorv1.EventType_EVENT_TYPE_MESSAGE_DELETED:
		return "message.deleted"
	case connectorv1.EventType_EVENT_TYPE_RECEIPT:
		return "receipt"
	case connectorv1.EventType_EVENT_TYPE_CHAT_UPDATED:
		return "chat.updated"
	case connectorv1.EventType_EVENT_TYPE_ACCOUNT_STATUS:
		return "account.status"
	default:
		return ""
	}
}
