package store

import (
	"context"
	"errors"
	"fmt"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

// SyncContacts upserts the contacts of one account. When replace is true it
// removes contacts that are no longer returned by the connector, which is only
// safe after a complete, unpaginated listing.
func (s *Store) SyncContacts(ctx context.Context, accountID, connectorName string, contacts []*connectorv1.Contact, replace bool) error {
	if s == nil || s.pool == nil {
		return errors.New("store: not configured")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if err := s.ensureAccount(ctx, tx, accountID, connectorName); err != nil {
		return err
	}
	ids := make([]string, 0, len(contacts))
	for _, contact := range contacts {
		if contact == nil || contact.GetId() == "" {
			continue
		}
		ids = append(ids, contact.GetId())
		if _, err := tx.Exec(ctx, `
			INSERT INTO contacts (id, account_id, display_name, phone, username, is_saved)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (id) DO UPDATE SET
				account_id = EXCLUDED.account_id,
				display_name = EXCLUDED.display_name,
				phone = EXCLUDED.phone,
				username = EXCLUDED.username,
				is_saved = EXCLUDED.is_saved,
				updated_at = now()`,
			contact.GetId(), accountID, contact.GetDisplayName(), contact.GetPhone(),
			contact.GetUsername(), contact.GetIsSaved()); err != nil {
			return fmt.Errorf("upsert contact: %w", err)
		}
	}
	if replace {
		if _, err := tx.Exec(ctx, `
			DELETE FROM contacts
			WHERE account_id = $1 AND NOT (id = ANY($2::text[]))`,
			accountID, ids); err != nil {
			return fmt.Errorf("delete stale contacts: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("sync contacts: %w", err)
	}
	return nil
}
