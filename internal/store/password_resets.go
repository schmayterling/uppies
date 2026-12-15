package store

import (
	"context"
	"database/sql"
	"errors"
)

// CreatePasswordReset replaces any outstanding reset link for the account.
func (s *Store) CreatePasswordReset(ctx context.Context, userID int64, tokenHash string, expiresAtMs, nowMs int64) error {
	return s.write(ctx, func(tx *transaction) error {
		if _, err := tx.ExecContext(ctx, "delete from password_resets where expires_at_ms <= ?", nowMs); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "delete from password_resets where user_id = ?", userID); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, "select exists (select 1 from users where id = ?)", userID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
		_, err := tx.ExecContext(ctx,
			"insert into password_resets (token_hash, user_id, expires_at_ms) values (?, ?, ?)",
			tokenHash, userID, expiresAtMs)
		return err
	})
}

// DeletePasswordReset invalidates one outstanding reset link.
func (s *Store) DeletePasswordReset(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, "delete from password_resets where token_hash = ?", tokenHash)
	return err
}

// HasValidPasswordReset reports whether an unexpired reset token is outstanding.
// ConsumePasswordReset still checks it atomically when committing the password.
func (s *Store) HasValidPasswordReset(ctx context.Context, tokenHash string, nowMs int64) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx,
		"select exists (select 1 from password_resets where token_hash = ? and expires_at_ms > ?)",
		tokenHash, nowMs).Scan(&exists)
	return exists, err
}

// ConsumePasswordReset sets the password once and ends every existing session.
func (s *Store) ConsumePasswordReset(ctx context.Context, tokenHash, passwordHash string, nowMs int64) error {
	return s.write(ctx, func(tx *transaction) error {
		var userID int64
		err := tx.QueryRowContext(ctx,
			"select user_id from password_resets where token_hash = ? and expires_at_ms > ?",
			tokenHash, nowMs).Scan(&userID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "update users set password_hash = ? where id = ?", passwordHash, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "delete from sessions where user_id = ?", userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "delete from password_resets where user_id = ?", userID); err != nil {
			return err
		}
		return nil
	})
}

// SetUserPassword lets an administrator set a password and revoke every
// session and outstanding reset link for that account.
func (s *Store) SetUserPassword(ctx context.Context, userID int64, passwordHash string) error {
	return s.write(ctx, func(tx *transaction) error {
		result, err := tx.ExecContext(ctx, "update users set password_hash = ? where id = ?", passwordHash, userID)
		if err != nil {
			return err
		}
		if err := requireOneRow(result); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "delete from sessions where user_id = ?", userID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "delete from password_resets where user_id = ?", userID)
		return err
	})
}
