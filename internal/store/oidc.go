package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
)

// OIDCIdentity is an external OpenID Connect identity linked to a local user.
type OIDCIdentity struct {
	Issuer     string
	Subject    string
	Email      string
	LinkedAtMs int64
}

// OIDCTransaction is a short-lived authorization transaction.
type OIDCTransaction struct {
	Nonce     string
	Verifier  string
	UserID    int64
	ReturnTo  string
	ExpiresAt int64
}

// ErrOIDCIdentityInUse means an identity or another identity from the same
// issuer is already linked to an account.
var ErrOIDCIdentityInUse = errors.New("OIDC identity is already linked")

func oidcIdentityHash(issuer, subject string) string {
	sum := sha256.Sum256([]byte(issuer + "\x00" + subject))
	return hex.EncodeToString(sum[:])
}

func oidcIssuerHash(issuer string) string {
	sum := sha256.Sum256([]byte(issuer))
	return hex.EncodeToString(sum[:])
}

// LinkOIDCIdentity links one issuer/subject pair to a local account. A user can
// link at most one identity from a given issuer.
func (s *Store) LinkOIDCIdentity(ctx context.Context, userID int64, issuer, subject, email string, linkedAtMs int64) error {
	if userID <= 0 || issuer == "" || len(issuer) > 2048 || subject == "" || len(subject) > 255 || len(email) > 320 {
		return errors.New("invalid OIDC identity")
	}
	identityHash, issuerHash := oidcIdentityHash(issuer, subject), oidcIssuerHash(issuer)
	return s.write(ctx, func(tx *transaction) error {
		var existingUser int64
		err := tx.QueryRowContext(ctx,
			"select user_id from oidc_identities where identity_hash = ?", identityHash).Scan(&existingUser)
		switch {
		case err == nil && existingUser != userID:
			return ErrOIDCIdentityInUse
		case err == nil:
			_, err = tx.ExecContext(ctx,
				"update oidc_identities set email = ? where identity_hash = ?", email, identityHash)
			return err
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}

		_, err = tx.ExecContext(ctx, `
			insert into oidc_identities (identity_hash, issuer_hash, issuer, subject, user_id, email, linked_at_ms)
			values (?, ?, ?, ?, ?, ?, ?)`,
			identityHash, issuerHash, issuer, subject, userID, email, linkedAtMs)
		if isUnique(err) {
			return ErrOIDCIdentityInUse
		}
		return err
	})
}

// OIDCUser returns the local account linked to an issuer/subject pair.
func (s *Store) OIDCUser(ctx context.Context, issuer, subject string) (int64, error) {
	var userID int64
	err := s.db.QueryRowContext(ctx,
		"select user_id from oidc_identities where identity_hash = ?", oidcIdentityHash(issuer, subject)).
		Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return userID, err
}

// OIDCIdentities lists the external identities linked to a local account.
func (s *Store) OIDCIdentities(ctx context.Context, userID int64) ([]OIDCIdentity, error) {
	rows, err := s.db.QueryContext(ctx,
		"select issuer, subject, email, linked_at_ms from oidc_identities where user_id = ? order by issuer",
		userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var identities []OIDCIdentity
	for rows.Next() {
		var identity OIDCIdentity
		if err := rows.Scan(&identity.Issuer, &identity.Subject, &identity.Email, &identity.LinkedAtMs); err != nil {
			return nil, err
		}
		identities = append(identities, identity)
	}
	return identities, rows.Err()
}

// UnlinkOIDCIdentity removes an identity only when it belongs to userID.
func (s *Store) UnlinkOIDCIdentity(ctx context.Context, userID int64, issuer, subject string) error {
	res, err := s.db.ExecContext(ctx,
		"delete from oidc_identities where user_id = ? and identity_hash = ?",
		userID, oidcIdentityHash(issuer, subject))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrNotFound
	}
	return nil
}

// SaveOIDCTransaction stores a one-time authorization transaction and prunes
// expired transactions in the same write.
func (s *Store) SaveOIDCTransaction(ctx context.Context, stateHash string, record OIDCTransaction, nowMs int64) error {
	if len(stateHash) != 64 || record.Nonce == "" || len(record.Nonce) > 128 ||
		len(record.Verifier) < 43 || len(record.Verifier) > 128 ||
		record.UserID < 0 || record.ReturnTo == "" || len(record.ReturnTo) > 2048 ||
		record.ExpiresAt <= nowMs {
		return errors.New("invalid OIDC transaction")
	}
	return s.write(ctx, func(tx *transaction) error {
		if _, err := tx.ExecContext(ctx, "delete from oidc_transactions where expires_at_ms <= ?", nowMs); err != nil {
			return err
		}
		var userID any
		if record.UserID != 0 {
			userID = record.UserID
		}
		_, err := tx.ExecContext(ctx, `
			insert into oidc_transactions (state_hash, nonce, verifier, user_id, return_to, expires_at_ms)
			values (?, ?, ?, ?, ?, ?)`,
			stateHash, record.Nonce, record.Verifier, userID, record.ReturnTo, record.ExpiresAt)
		if isUnique(err) {
			return errors.New("OIDC transaction state collision")
		}
		return err
	})
}

// ConsumeOIDCTransaction returns and deletes an unexpired transaction. It can
// be consumed only once.
func (s *Store) ConsumeOIDCTransaction(ctx context.Context, stateHash string, nowMs int64) (OIDCTransaction, error) {
	var record OIDCTransaction
	err := s.write(ctx, func(tx *transaction) error {
		var userID sql.NullInt64
		err := tx.QueryRowContext(ctx, `
			select nonce, verifier, user_id, return_to, expires_at_ms
			from oidc_transactions where state_hash = ? and expires_at_ms > ?`,
			stateHash, nowMs).Scan(&record.Nonce, &record.Verifier, &userID,
			&record.ReturnTo, &record.ExpiresAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if userID.Valid {
			record.UserID = userID.Int64
		}
		_, err = tx.ExecContext(ctx, "delete from oidc_transactions where state_hash = ?", stateHash)
		return err
	})
	return record, err
}
