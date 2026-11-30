package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/gotd/td/telegram/updates"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// StateStorage stores the Telegram update checkpoints, channel pts and the
// access hashes the updates manager needs to recover gaps after a restart.
type StateStorage struct {
	pool      *pgxpool.Pool
	accountID string
}

var (
	_ updates.StateStorage        = (*StateStorage)(nil)
	_ updates.ChannelAccessHasher = (*StateStorage)(nil)
	_ updates.UserAccessHasher    = (*StateStorage)(nil)
)

// GetState implements updates.StateStorage.
func (s *StateStorage) GetState(ctx context.Context, userID int64) (updates.State, bool, error) {
	var state updates.State
	err := s.pool.QueryRow(ctx, `
		SELECT pts, qts, date, seq FROM telegram_update_states
		WHERE account_id = $1 AND user_id = $2`, s.accountID, userID).
		Scan(&state.Pts, &state.Qts, &state.Date, &state.Seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return updates.State{}, false, nil
	}
	if err != nil {
		return updates.State{}, false, fmt.Errorf("get telegram update state: %w", err)
	}
	return state, true, nil
}

// SetState implements updates.StateStorage. A full state reset also forgets
// the per-channel pts, which no longer belong to the new checkpoint.
func (s *StateStorage) SetState(ctx context.Context, userID int64, state updates.State) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("set telegram update state: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		DELETE FROM telegram_channels WHERE account_id = $1 AND user_id = $2`,
		s.accountID, userID); err != nil {
		return fmt.Errorf("set telegram update state: clear channels: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO telegram_update_states (account_id, user_id, pts, qts, date, seq)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (account_id, user_id) DO UPDATE
		SET pts = EXCLUDED.pts, qts = EXCLUDED.qts,
		    date = EXCLUDED.date, seq = EXCLUDED.seq, updated_at = now()`,
		s.accountID, userID, state.Pts, state.Qts, state.Date, state.Seq); err != nil {
		return fmt.Errorf("set telegram update state: upsert: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("set telegram update state: commit: %w", err)
	}
	return nil
}

// SetPts implements updates.StateStorage.
func (s *StateStorage) SetPts(ctx context.Context, userID int64, pts int) error {
	return s.updateStateField(ctx, userID, "pts", pts)
}

// SetQts implements updates.StateStorage.
func (s *StateStorage) SetQts(ctx context.Context, userID int64, qts int) error {
	return s.updateStateField(ctx, userID, "qts", qts)
}

// SetDate implements updates.StateStorage.
func (s *StateStorage) SetDate(ctx context.Context, userID int64, date int) error {
	return s.updateStateField(ctx, userID, "date", date)
}

// SetSeq implements updates.StateStorage.
func (s *StateStorage) SetSeq(ctx context.Context, userID int64, seq int) error {
	return s.updateStateField(ctx, userID, "seq", seq)
}

// SetDateSeq implements updates.StateStorage.
func (s *StateStorage) SetDateSeq(ctx context.Context, userID int64, date, seq int) error {
	command, err := s.pool.Exec(ctx, `
		UPDATE telegram_update_states SET date = $3, seq = $4, updated_at = now()
		WHERE account_id = $1 AND user_id = $2`, s.accountID, userID, date, seq)
	if err != nil {
		return fmt.Errorf("set telegram update date/seq: %w", err)
	}
	return requireStateRow(command.RowsAffected())
}

func (s *StateStorage) updateStateField(ctx context.Context, userID int64, column string, value int) error {
	// column is a fixed internal name, never caller-controlled.
	command, err := s.pool.Exec(ctx, `
		UPDATE telegram_update_states SET `+column+` = $3, updated_at = now()
		WHERE account_id = $1 AND user_id = $2`, s.accountID, userID, value)
	if err != nil {
		return fmt.Errorf("set telegram update %s: %w", column, err)
	}
	return requireStateRow(command.RowsAffected())
}

func requireStateRow(rows int64) error {
	if rows == 0 {
		return errors.New("telegram update state does not exist")
	}
	return nil
}

// GetChannelPts implements updates.StateStorage.
func (s *StateStorage) GetChannelPts(ctx context.Context, userID, channelID int64) (int, bool, error) {
	var pts int
	err := s.pool.QueryRow(ctx, `
		SELECT pts FROM telegram_channels
		WHERE account_id = $1 AND user_id = $2 AND channel_id = $3`,
		s.accountID, userID, channelID).Scan(&pts)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("get telegram channel pts: %w", err)
	}
	return pts, true, nil
}

// SetChannelPts implements updates.StateStorage.
func (s *StateStorage) SetChannelPts(ctx context.Context, userID, channelID int64, pts int) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO telegram_channels (account_id, user_id, channel_id, pts)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (account_id, user_id, channel_id) DO UPDATE SET pts = EXCLUDED.pts`,
		s.accountID, userID, channelID, pts)
	if err != nil {
		return fmt.Errorf("set telegram channel pts: %w", err)
	}
	return nil
}

// ForEachChannels implements updates.StateStorage.
func (s *StateStorage) ForEachChannels(ctx context.Context, userID int64, f func(context.Context, int64, int) error) error {
	rows, err := s.pool.Query(ctx, `
		SELECT channel_id, pts FROM telegram_channels
		WHERE account_id = $1 AND user_id = $2`, s.accountID, userID)
	if err != nil {
		return fmt.Errorf("list telegram channels: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var channelID int64
		var pts int
		if err := rows.Scan(&channelID, &pts); err != nil {
			return fmt.Errorf("scan telegram channel: %w", err)
		}
		if err := f(ctx, channelID, pts); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate telegram channels: %w", err)
	}
	return nil
}

// SetChannelAccessHash implements updates.ChannelAccessHasher.
func (s *StateStorage) SetChannelAccessHash(ctx context.Context, userID, channelID, accessHash int64) error {
	return s.setAccessHash(ctx, userID, "channel", channelID, accessHash)
}

// GetChannelAccessHash implements updates.ChannelAccessHasher.
func (s *StateStorage) GetChannelAccessHash(ctx context.Context, userID, channelID int64) (int64, bool, error) {
	return s.getAccessHash(ctx, userID, "channel", channelID)
}

// SetUserAccessHash implements updates.UserAccessHasher.
func (s *StateStorage) SetUserAccessHash(ctx context.Context, userID, targetUserID, accessHash int64) error {
	return s.setAccessHash(ctx, userID, "user", targetUserID, accessHash)
}

// GetUserAccessHash implements updates.UserAccessHasher.
func (s *StateStorage) GetUserAccessHash(ctx context.Context, userID, targetUserID int64) (int64, bool, error) {
	return s.getAccessHash(ctx, userID, "user", targetUserID)
}

func (s *StateStorage) setAccessHash(ctx context.Context, userID int64, kind string, targetID, accessHash int64) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO telegram_access_hashes (account_id, user_id, kind, target_id, access_hash)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (account_id, user_id, kind, target_id) DO UPDATE
		SET access_hash = EXCLUDED.access_hash`,
		s.accountID, userID, kind, targetID, accessHash)
	if err != nil {
		return fmt.Errorf("set telegram %s access hash: %w", kind, err)
	}
	return nil
}

func (s *StateStorage) getAccessHash(ctx context.Context, userID int64, kind string, targetID int64) (int64, bool, error) {
	var accessHash int64
	err := s.pool.QueryRow(ctx, `
		SELECT access_hash FROM telegram_access_hashes
		WHERE account_id = $1 AND user_id = $2 AND kind = $3 AND target_id = $4`,
		s.accountID, userID, kind, targetID).Scan(&accessHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("get telegram %s access hash: %w", kind, err)
	}
	return accessHash, true, nil
}
