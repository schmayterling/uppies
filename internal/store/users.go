package store

import (
	"context"
	"database/sql"
	"errors"
)

// HasUsers reports whether a user account exists.
func (s *Store) HasUsers(ctx context.Context) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, "select exists (select 1 from users)").Scan(&exists)
	return exists, err
}

// CreateFirstUser creates the initial admin account. It returns false and creates
// nothing when an account already exists.
func (s *Store) CreateFirstUser(ctx context.Context, username, passwordHash string, nowMs int64) (bool, error) {
	var created bool
	err := s.write(ctx, func(tx *transaction) error {
		res, err := tx.ExecContext(ctx, `
			insert into users (username, password_hash, created_at_ms, role)
			select ?, ?, ?, 'admin' where not exists (select 1 from users)`, username, passwordHash, nowMs)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		created = n == 1
		return err
	})
	return created && err == nil, err
}

// UserPasswordHash returns the id and password hash for a username, or ErrNotFound.
func (s *Store) UserPasswordHash(ctx context.Context, username string) (int64, string, error) {
	var id int64
	var hash string
	err := s.db.QueryRowContext(ctx, "select id, password_hash from users where username = ?", username).
		Scan(&id, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", ErrNotFound
	}
	return id, hash, err
}

// Session idle policy (AUTH-08): a session dies after 24h without use
// even though its absolute expiry is 30 days. last_seen_at_ms = 0 marks
// pre-v44 rows whose activity is unknown; they live until absolute
// expiry and gain a baseline on first touch.
const (
	sessionIdleTimeoutMs   = 24 * 60 * 60 * 1000
	sessionTouchThrottleMs = 5 * 60 * 1000
)

// sessionLive reports whether a session is usable at nowMs. Subtraction
// forms keep it safe under clock skew (a future lastSeen never kills).
func sessionLive(nowMs, expiresAtMs, lastSeenMs int64) bool {
	if nowMs >= expiresAtMs {
		return false
	}
	if lastSeenMs == 0 {
		return true
	}
	return nowMs-lastSeenMs <= sessionIdleTimeoutMs
}

// sessionShouldTouch reports whether last_seen should slide to nowMs:
// baseline unknown rows always, otherwise at most once per throttle
// window so hot sessions do not write on every request.
func sessionShouldTouch(nowMs, lastSeenMs int64) bool {
	if lastSeenMs == 0 {
		return true
	}
	return nowMs-lastSeenMs > sessionTouchThrottleMs
}

// touchSession slides last_seen to nowMs. Failures are swallowed: the
// absolute expiry still bounds the session, and a transient write
// error must not log a legitimately signed-in user out.
func (s *Store) touchSession(ctx context.Context, tokenHash string, nowMs int64) {
	_, _ = s.db.ExecContext(ctx,
		"update sessions set last_seen_at_ms = ? where token_hash = ?", nowMs, tokenHash)
}

// CreateSession stores a session and drops the ones that have expired.
func (s *Store) CreateSession(ctx context.Context, tokenHash string, userID, nowMs, expiresAtMs int64) error {
	return s.createSession(ctx, tokenHash, userID, nowMs, expiresAtMs, "", "")
}

// CreateSessionInfo is CreateSession with the caller's IP and
// User-Agent recorded for the session-list UI (AUTH-08).
func (s *Store) CreateSessionInfo(ctx context.Context, tokenHash string, userID, nowMs, expiresAtMs int64, ipAddress, userAgent string) error {
	return s.createSession(ctx, tokenHash, userID, nowMs, expiresAtMs, ipAddress, userAgent)
}

func (s *Store) createSession(ctx context.Context, tokenHash string, userID, nowMs, expiresAtMs int64, ipAddress, userAgent string) error {
	if len(userAgent) > 512 {
		userAgent = userAgent[:512]
	}
	return s.write(ctx, func(tx *transaction) error {
		if _, err := tx.ExecContext(ctx, "delete from sessions where expires_at_ms <= ?", nowMs); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"insert into sessions (token_hash, user_id, expires_at_ms, created_at_ms, last_seen_at_ms, ip_address, user_agent) values (?, ?, ?, ?, ?, ?, ?)",
			tokenHash, userID, expiresAtMs, nowMs, nowMs, ipAddress, userAgent)
		return err
	})
}

// SessionInfo is one live session as shown in the profile UI.
// TokenHash is a lookup key only: presenting it as a credential
// hashes to a different value, so carrying it in a revoke form is safe.
type SessionInfo struct {
	TokenHash    string
	CreatedAtMs  int64
	LastSeenAtMs int64
	ExpiresAtMs  int64
	IPAddress    string
	UserAgent    string
}

// UserSessions lists a user's live sessions, most recently active first.
func (s *Store) UserSessions(ctx context.Context, userID, nowMs int64) ([]SessionInfo, error) {
	rows, err := s.db.QueryContext(ctx, `
		select token_hash, created_at_ms, last_seen_at_ms, expires_at_ms, ip_address, user_agent
		from sessions where user_id = ? and expires_at_ms > ? order by last_seen_at_ms desc`, userID, nowMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sessions []SessionInfo
	for rows.Next() {
		var info SessionInfo
		if err := rows.Scan(&info.TokenHash, &info.CreatedAtMs, &info.LastSeenAtMs, &info.ExpiresAtMs, &info.IPAddress, &info.UserAgent); err != nil {
			return nil, err
		}
		if sessionLive(nowMs, info.ExpiresAtMs, info.LastSeenAtMs) {
			sessions = append(sessions, info)
		}
	}
	return sessions, rows.Err()
}

// RevokeSession ends one of the user's own sessions.
func (s *Store) RevokeSession(ctx context.Context, userID int64, tokenHash string) error {
	res, err := s.db.ExecContext(ctx,
		"delete from sessions where user_id = ? and token_hash = ?", userID, tokenHash)
	if err != nil {
		return err
	}
	return requireOneRow(res)
}

// SessionUser returns the user id of a live session, or ErrNotFound.
func (s *Store) SessionUser(ctx context.Context, tokenHash string, nowMs int64) (int64, error) {
	var userID, expiresAtMs, lastSeenMs int64
	err := s.db.QueryRowContext(ctx,
		"select user_id, expires_at_ms, last_seen_at_ms from sessions where token_hash = ?", tokenHash).
		Scan(&userID, &expiresAtMs, &lastSeenMs)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	if !sessionLive(nowMs, expiresAtMs, lastSeenMs) {
		return 0, ErrNotFound
	}
	if sessionShouldTouch(nowMs, lastSeenMs) {
		s.touchSession(ctx, tokenHash, nowMs)
	}
	return userID, nil
}

// SessionAccount returns the account behind a live session, or ErrNotFound.
func (s *Store) SessionAccount(ctx context.Context, tokenHash string, nowMs int64) (User, error) {
	var user User
	var expiresAtMs, lastSeenMs, enrolledAtMs int64
	err := s.db.QueryRowContext(ctx, `
		select users.id, users.username, users.email, users.role, users.theme, users.accent_hue, users.created_at_ms,
			sessions.expires_at_ms, sessions.last_seen_at_ms, users.totp_enrolled_at_ms
		from sessions join users on users.id = sessions.user_id
		where sessions.token_hash = ?`, tokenHash).
		Scan(&user.ID, &user.Username, &user.Email, &user.Role, &user.Theme, &user.AccentHue, &user.CreatedAtMs,
			&expiresAtMs, &lastSeenMs, &enrolledAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	if !sessionLive(nowMs, expiresAtMs, lastSeenMs) {
		return User{}, ErrNotFound
	}
	user.MFAEnrolled = enrolledAtMs != 0
	if sessionShouldTouch(nowMs, lastSeenMs) {
		s.touchSession(ctx, tokenHash, nowMs)
	}
	return user, nil
}

// DeleteSession ends a session.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, "delete from sessions where token_hash = ?", tokenHash)
	return err
}
