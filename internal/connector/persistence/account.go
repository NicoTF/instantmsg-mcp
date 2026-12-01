package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// EnsureAccount inserts the account row when it does not exist yet. It never
// overwrites the display name or status: those are managed by SetAccountStatus.
func EnsureAccount(ctx context.Context, execer Execer, accountID, connector string) error {
	if connector == "" {
		return errors.New("ensure connector account: connector is required")
	}
	_, err := execer.Exec(ctx, `
		INSERT INTO accounts (id, connector, display_name, status)
		VALUES ($1, $2, '', 'offline')
		ON CONFLICT (id) DO UPDATE SET connector = EXCLUDED.connector, updated_at = now()`,
		accountID, connector)
	if err != nil {
		return fmt.Errorf("ensure %s account: %w", connector, err)
	}
	return nil
}

// SetAccountStatus persists the account status, display name and capabilities.
func SetAccountStatus(ctx context.Context, execer Execer, accountID, connector, status, displayName string, capabilities any) error {
	if capabilities == nil {
		capabilities = map[string]any{}
	}
	encoded, err := json.Marshal(capabilities)
	if err != nil {
		return fmt.Errorf("encode %s capabilities: %w", connector, err)
	}
	command, err := execer.Exec(ctx, `
		UPDATE accounts
		SET status = $2, display_name = $3, capabilities = $4, updated_at = now()
		WHERE id = $1`,
		accountID, status, displayName, string(encoded))
	if err != nil {
		return fmt.Errorf("update %s account: %w", connector, err)
	}
	if command.RowsAffected() == 0 {
		return fmt.Errorf("update %s account: account %q does not exist", connector, accountID)
	}
	return nil
}
