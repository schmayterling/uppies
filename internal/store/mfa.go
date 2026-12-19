package store

import (
	"context"
	"database/sql"
	"errors"
)

// MFAState is the TOTP enrollment state of one account. Secrets are
// ciphertext (AES-GCM, key held by the web layer); the store never sees
// plaintext or keys.
type MFAState struct {
	PendingSecretEnc   string
	PendingExpiresAtMs int64
	SecretEnc          string
	EnrolledAtMs       int64
	LastUsedStep       int64
}

func (m MFAState) Enrolled() bool { return m.EnrolledAtMs != 0 && m.SecretEnc != "" }

// MFAState returns the MFA enrollment state for a user.
func (s *Store) MFAState(ctx context.Context, userID int64) (MFAState, error) {
	var state MFAState
	err := s.db.QueryRowContext(ctx, `
		select totp_pending_secret_enc, totp_pending_expires_at_ms, totp_secret_enc,
			totp_enrolled_at_ms, totp_last_used_step
		from users where id = ?`, userID).
		Scan(&state.PendingSecretEnc, &state.PendingExpiresAtMs, &state.SecretEnc,
			&state.EnrolledAtMs, &state.LastUsedStep)
	if errors.Is(err, sql.ErrNoRows) {
		return MFAState{}, ErrNotFound
	}
	return state, err
}

// SetMFAPending stores a not-yet-confirmed enrollment secret. Confirming
// (ConfirmMFA) is the only path that activates it, so an aborted
// enrollment never destroys a working factor.
func (s *Store) SetMFAPending(ctx context.Context, userID int64, secretEnc string, expiresAtMs int64) error {
	res, err := s.db.ExecContext(ctx,
		"update users set totp_pending_secret_enc = ?, totp_pending_expires_at_ms = ? where id = ?",
		secretEnc, expiresAtMs, userID)
	if err != nil {
		return err
	}
	return requireOneRow(res)
}

// ConfirmMFA promotes the pending secret to active, stamps enrollment,
// and records the confirming step so that code cannot be replayed.
func (s *Store) ConfirmMFA(ctx context.Context, userID, step, nowMs int64) error {
	return s.write(ctx, func(tx *transaction) error {
		res, err := tx.ExecContext(ctx, `
			update users set totp_secret_enc = totp_pending_secret_enc,
				totp_pending_secret_enc = '', totp_pending_expires_at_ms = 0,
				totp_enrolled_at_ms = ?, totp_last_used_step = ?
			where id = ? and totp_pending_secret_enc <> '' and totp_pending_expires_at_ms > ?`,
			nowMs, step, userID, nowMs)
		if err != nil {
			return err
		}
		return requireOneRow(res)
	})
}

// DisableMFA clears all enrollment state, recovery codes, and pending
// logins for a user. Session revocation is the caller's job.
func (s *Store) DisableMFA(ctx context.Context, userID int64) error {
	return s.write(ctx, func(tx *transaction) error {
		res, err := tx.ExecContext(ctx, `
			update users set totp_pending_secret_enc = '', totp_pending_expires_at_ms = 0,
				totp_secret_enc = '', totp_enrolled_at_ms = 0, totp_last_used_step = 0
			where id = ?`, userID)
		if err != nil {
			return err
		}
		if err := requireOneRow(res); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "delete from mfa_recovery_codes where user_id = ?", userID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "delete from mfa_pending_logins where user_id = ?", userID)
		return err
	})
}

// ConsumeMFAStep atomically claims a TOTP counter value for a user.
// It reports false when the step was already used (replay inside the
// acceptance window) — the check and the stamp are one update.
func (s *Store) ConsumeMFAStep(ctx context.Context, userID, step int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		"update users set totp_last_used_step = ? where id = ? and totp_last_used_step < ?",
		step, userID, step)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// CreateMFAChallenge stores a short-lived post-first-factor login
// challenge and prunes expired ones in the same write. The challenge
// token hash is lookup-only: the raw token lives in its own cookie
// and can never satisfy the sessions table (token-type separation).
func (s *Store) CreateMFAChallenge(ctx context.Context, userID int64, tokenHash string, expiresAtMs, nowMs int64) error {
	return s.write(ctx, func(tx *transaction) error {
		if _, err := tx.ExecContext(ctx, "delete from mfa_pending_logins where expires_at_ms <= ?", nowMs); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"insert into mfa_pending_logins (token_hash, user_id, expires_at_ms, attempts) values (?, ?, ?, 0)",
			tokenHash, userID, expiresAtMs)
		return err
	})
}

// MFAChallenge is a pending post-first-factor login.
type MFAChallenge struct {
	UserID    int64
	Attempts  int
	ExpiresAt int64
}

// MFAChallengeByHash returns a live challenge, or ErrNotFound.
func (s *Store) MFAChallengeByHash(ctx context.Context, tokenHash string, nowMs int64) (MFAChallenge, error) {
	var c MFAChallenge
	err := s.db.QueryRowContext(ctx,
		"select user_id, attempts, expires_at_ms from mfa_pending_logins where token_hash = ? and expires_at_ms > ?",
		tokenHash, nowMs).Scan(&c.UserID, &c.Attempts, &c.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return MFAChallenge{}, ErrNotFound
	}
	return c, err
}

// RecordMFAChallengeFailure counts a failed verification attempt and
// deletes the challenge once maxAttempts is reached.
func (s *Store) RecordMFAChallengeFailure(ctx context.Context, tokenHash string, maxAttempts int) error {
	return s.write(ctx, func(tx *transaction) error {
		var attempts int
		err := tx.QueryRowContext(ctx,
			"select attempts from mfa_pending_logins where token_hash = ?", tokenHash).Scan(&attempts)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		attempts++
		if attempts >= maxAttempts {
			_, err = tx.ExecContext(ctx, "delete from mfa_pending_logins where token_hash = ?", tokenHash)
			return err
		}
		_, err = tx.ExecContext(ctx,
			"update mfa_pending_logins set attempts = ? where token_hash = ?", attempts, tokenHash)
		return err
	})
}

// DeleteMFAChallenge ends a challenge (success, expiry, give-up).
func (s *Store) DeleteMFAChallenge(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, "delete from mfa_pending_logins where token_hash = ?", tokenHash)
	return err
}

// ReplaceRecoveryCodes stores fresh recovery-code hashes, discarding
// any previous set (regeneration invalidates the old codes).
func (s *Store) ReplaceRecoveryCodes(ctx context.Context, userID int64, codeHashes []string, nowMs int64) error {
	return s.write(ctx, func(tx *transaction) error {
		if _, err := tx.ExecContext(ctx, "delete from mfa_recovery_codes where user_id = ?", userID); err != nil {
			return err
		}
		for _, hash := range codeHashes {
			if _, err := tx.ExecContext(ctx,
				"insert into mfa_recovery_codes (code_hash, user_id, created_at_ms, used_at_ms) values (?, ?, ?, null)",
				hash, userID, nowMs); err != nil {
				return err
			}
		}
		return nil
	})
}

// ConsumeRecoveryCode spends one unused recovery code atomically in a
// single conditional update, so a code can never be used twice.
func (s *Store) ConsumeRecoveryCode(ctx context.Context, userID int64, codeHash string, nowMs int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		"update mfa_recovery_codes set used_at_ms = ? where code_hash = ? and user_id = ? and used_at_ms is null",
		nowMs, codeHash, userID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
