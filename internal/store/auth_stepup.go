package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
)

// loginAttemptWindowMs mirrors the web layer's 5-minute limiter
// window for the persisted per-account counter (AUTH-03 phase 2).
const loginAttemptWindowMs = 5 * 60 * 1000

func hashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// loginAttemptsLive reports whether a persisted counter blocks at nowMs:
// at least limit failures inside a fixed window anchored at the first.
func loginAttemptsLive(failures int, windowStartMs, nowMs int64, limit int) bool {
	if failures < limit {
		return false
	}
	return nowMs-windowStartMs < loginAttemptWindowMs
}

// LoginAttemptBlocked reports whether the persisted counter for key
// (an account key such as "acct:may" or "uid:5") blocks at nowMs.
func (s *Store) LoginAttemptBlocked(ctx context.Context, key string, nowMs int64, limit int) (bool, error) {
	var failures int
	var windowStartMs int64
	err := s.db.QueryRowContext(ctx,
		"select failures, window_start_ms from login_attempts where key_hash = ?", hashKey(key)).
		Scan(&failures, &windowStartMs)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return loginAttemptsLive(failures, windowStartMs, nowMs, limit), nil
}

// RecordLoginFailure adds one failure to the persisted counter for
// key, starting a fresh window when the previous one has expired.
// Expired rows are pruned opportunistically in the same write.
func (s *Store) RecordLoginFailure(ctx context.Context, key string, nowMs int64) error {
	keyHash := hashKey(key)
	return s.write(ctx, func(tx *transaction) error {
		if _, err := tx.ExecContext(ctx,
			"delete from login_attempts where updated_at_ms < ?", nowMs-loginAttemptWindowMs); err != nil {
			return err
		}
		var failures int
		var windowStartMs int64
		err := tx.QueryRowContext(ctx,
			"select failures, window_start_ms from login_attempts where key_hash = ?", keyHash).
			Scan(&failures, &windowStartMs)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = tx.ExecContext(ctx,
				"insert into login_attempts (key_hash, failures, window_start_ms, updated_at_ms) values (?, 1, ?, ?)",
				keyHash, nowMs, nowMs)
			return err
		}
		if err != nil {
			return err
		}
		if nowMs-windowStartMs >= loginAttemptWindowMs {
			failures, windowStartMs = 0, nowMs
		}
		_, err = tx.ExecContext(ctx,
			"update login_attempts set failures = ?, window_start_ms = ?, updated_at_ms = ? where key_hash = ?",
			failures+1, windowStartMs, nowMs, keyHash)
		return err
	})
}

// ResetLoginFailures clears the persisted counter for key (on
// successful authentication).
func (s *Store) ResetLoginFailures(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, "delete from login_attempts where key_hash = ?", hashKey(key))
	return err
}

// SetPendingEmail stores a proposed email change awaiting confirmation
// at the new address (AUTH-14). The account's live email is untouched
// until ConfirmPendingEmail.
func (s *Store) SetPendingEmail(ctx context.Context, userID int64, email, tokenHash string, expiresAtMs int64) error {
	res, err := s.db.ExecContext(ctx,
		`update users set pending_email = ?, pending_email_token_hash = ?,
			pending_email_expires_at_ms = ? where id = ?`,
		email, tokenHash, expiresAtMs, userID)
	if err != nil {
		return err
	}
	return requireOneRow(res)
}

// ConfirmPendingEmail atomically applies a pending email change whose
// token hash matches and is unexpired. It returns the user ID and the
// previous address (for notification).
func (s *Store) ConfirmPendingEmail(ctx context.Context, tokenHash string, nowMs int64) (int64, string, error) {
	var userID int64
	var previousEmail string
	err := s.write(ctx, func(tx *transaction) error {
		var pendingEmail string
		err := tx.QueryRowContext(ctx,
			`select id, email, pending_email from users
			 where pending_email_token_hash = ? and pending_email_expires_at_ms > ?`,
			tokenHash, nowMs).Scan(&userID, &previousEmail, &pendingEmail)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			`update users set email = ?, pending_email = '',
				pending_email_token_hash = '', pending_email_expires_at_ms = 0 where id = ?`,
			pendingEmail, userID)
		return err
	})
	return userID, previousEmail, err
}

// ClearPendingEmail discards any pending email change for a user.
func (s *Store) ClearPendingEmail(ctx context.Context, userID int64) error {
	_, err := s.db.ExecContext(ctx,
		`update users set pending_email = '', pending_email_token_hash = '',
			pending_email_expires_at_ms = 0 where id = ?`, userID)
	return err
}

// CreateAuthStepUp stores one short-lived IdP step-up proof (AUTH-06
// SSO-only path) and prunes expired step-ups in the same write.
func (s *Store) CreateAuthStepUp(ctx context.Context, userID int64, tokenHash string, expiresAtMs, nowMs int64) error {
	return s.write(ctx, func(tx *transaction) error {
		if _, err := tx.ExecContext(ctx, "delete from auth_stepups where expires_at_ms <= ?", nowMs); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"insert into auth_stepups (token_hash, user_id, expires_at_ms) values (?, ?, ?)",
			tokenHash, userID, expiresAtMs)
		return err
	})
}

// ConsumeAuthStepUp reports and spends a step-up proof for one user.
// Single-use: the row is deleted as part of the check.
func (s *Store) ConsumeAuthStepUp(ctx context.Context, userID int64, tokenHash string, nowMs int64) (bool, error) {
	var used bool
	err := s.write(ctx, func(tx *transaction) error {
		var id int64
		err := tx.QueryRowContext(ctx,
			"select user_id from auth_stepups where token_hash = ? and expires_at_ms > ?",
			tokenHash, nowMs).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if id != userID {
			return nil
		}
		_, err = tx.ExecContext(ctx, "delete from auth_stepups where token_hash = ?", tokenHash)
		used = err == nil
		return err
	})
	return used, err
}
