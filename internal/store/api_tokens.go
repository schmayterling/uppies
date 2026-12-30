package store

import (
	"context"
	"database/sql"
	"errors"
)

// APIToken is credential metadata safe for the admin UI. The digest is only
// used to look up a token during authentication.
type APIToken struct {
	ID              int64
	Name            string
	Owner           string
	CreatedAtMs     int64
	ExpiresAtMs     int64
	RevokedAtMs     int64
	PermissionCount int
	// LastUsedAtMs is when the token last authenticated successfully
	// (0 = never used). Tracked so a leaked-but-unused token is visible
	// as such in the admin UI (AUTH-16).
	LastUsedAtMs int64
}

const apiTokenMetadata = `
	select t.id, t.name, u.username, t.created_at_ms, t.expires_at_ms, t.revoked_at_ms,
		(select count(*) from api_token_permissions p where p.token_id = t.id),
		t.last_used_at_ms
	from api_tokens t join users u on u.id = t.user_id`

func scanAPIToken(row rowScanner) (APIToken, error) {
	var t APIToken
	var revoked, lastUsed sql.NullInt64
	err := row.Scan(&t.ID, &t.Name, &t.Owner, &t.CreatedAtMs, &t.ExpiresAtMs, &revoked, &t.PermissionCount, &lastUsed)
	t.RevokedAtMs = revoked.Int64
	t.LastUsedAtMs = lastUsed.Int64
	return t, err
}

func (s *Store) APITokens(ctx context.Context) ([]APIToken, error) {
	rows, err := s.db.QueryContext(ctx, apiTokenMetadata+" order by t.id desc")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tokens []APIToken
	for rows.Next() {
		token, err := scanAPIToken(rows)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	return tokens, rows.Err()
}

func (s *Store) APIToken(ctx context.Context, id int64) (APIToken, []string, error) {
	token, err := scanAPIToken(s.db.QueryRowContext(ctx, apiTokenMetadata+" where t.id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return APIToken{}, nil, ErrNotFound
	}
	if err != nil {
		return APIToken{}, nil, err
	}
	rows, err := s.db.QueryContext(ctx, "select permission from api_token_permissions where token_id = ? order by permission", id)
	if err != nil {
		return APIToken{}, nil, err
	}
	defer rows.Close()
	var permissions []string
	for rows.Next() {
		var permission string
		if err := rows.Scan(&permission); err != nil {
			return APIToken{}, nil, err
		}
		permissions = append(permissions, permission)
	}
	return token, permissions, rows.Err()
}

func (s *Store) CreateAPIToken(
	ctx context.Context, userID int64, name, tokenHash string, nowMs, expiresAtMs int64, permissions []string,
) error {
	return s.write(ctx, func(tx *transaction) error {
		var id int64
		err := tx.QueryRowContext(ctx, `
			insert into api_tokens (user_id, name, token_hash, created_at_ms, expires_at_ms)
			values (?, ?, ?, ?, ?) returning id`, userID, name, tokenHash, nowMs, expiresAtMs).Scan(&id)
		if err != nil {
			return err
		}
		return insertAPITokenPermissions(ctx, tx, id, permissions)
	})
}

func insertAPITokenPermissions(ctx context.Context, tx *transaction, id int64, permissions []string) error {
	for _, permission := range permissions {
		if _, err := tx.ExecContext(ctx,
			"insert into api_token_permissions (token_id, permission) values (?, ?)", id, permission); err != nil {
			return err
		}
	}
	return nil
}

// SetAPITokenPermissions replaces a live token's grants as a single change.
func (s *Store) SetAPITokenPermissions(ctx context.Context, id, nowMs int64, permissions []string) error {
	return s.write(ctx, func(tx *transaction) error {
		var active bool
		err := tx.QueryRowContext(ctx, `
			select exists (select 1 from api_tokens where id = ? and revoked_at_ms is null and expires_at_ms > ?)`,
			id, nowMs).Scan(&active)
		if err != nil {
			return err
		}
		if !active {
			return ErrNotFound
		}
		if _, err := tx.ExecContext(ctx, "delete from api_token_permissions where token_id = ?", id); err != nil {
			return err
		}
		return insertAPITokenPermissions(ctx, tx, id, permissions)
	})
}

func (s *Store) RevokeAPIToken(ctx context.Context, id, nowMs int64) error {
	res, err := s.db.ExecContext(ctx, "update api_tokens set revoked_at_ms = ? where id = ? and revoked_at_ms is null", nowMs, id)
	if err != nil {
		return err
	}
	return requireOneRow(res)
}

// apiTokenLastUsedThrottleMs bounds last-used writes to one per hour
// per token: API clients poll, and the credential row must not become
// a hot write on every request (AUTH-16).
const apiTokenLastUsedThrottleMs = 60 * 60 * 1000

func shouldRecordLastUsed(nowMs, lastUsedMs int64) bool {
	if lastUsedMs == 0 {
		return true
	}
	return nowMs-lastUsedMs > apiTokenLastUsedThrottleMs
}

// APITokenAllows checks a live credential and one exact permission in the same
// read. It returns ErrNotFound for unknown, expired or revoked credentials.
// A successful check with a concrete permission records last-used
// (throttled); the empty-permission authentication probe used for
// 405/404 handling does not count as use.
func (s *Store) APITokenAllows(ctx context.Context, tokenHash, permission string, nowMs int64) (bool, error) {
	var id int64
	var lastUsedMs sql.NullInt64
	var allowed bool
	err := s.db.QueryRowContext(ctx, `
		select t.id, t.last_used_at_ms,
			exists (select 1 from api_token_permissions p where p.token_id = t.id and p.permission = ?)
		from api_tokens t join users u on u.id = t.user_id
		where t.token_hash = ? and t.expires_at_ms > ? and t.revoked_at_ms is null and u.role = 'admin'`,
		permission, tokenHash, nowMs).Scan(&id, &lastUsedMs, &allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	if allowed && permission != "" && shouldRecordLastUsed(nowMs, lastUsedMs.Int64) {
		// Best effort like session touch: a failed bookkeeping write
		// must not deny a valid credential.
		_, _ = s.db.ExecContext(ctx,
			"update api_tokens set last_used_at_ms = ? where id = ?", nowMs, id)
	}
	return allowed, nil
}
