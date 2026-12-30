package store

import (
	"context"
	"errors"
	"testing"

	"pgregory.net/rapid"
)

func TestSessionLiveProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := rapid.Int64Range(0, 1<<62).Draw(t, "now")
		expires := rapid.Int64Range(0, 1<<62).Draw(t, "expires")
		lastSeen := rapid.Int64Range(0, 1<<62).Draw(t, "last_seen")

		live := sessionLive(now, expires, lastSeen)
		if now >= expires && live {
			t.Fatalf("live past absolute expiry: now=%d expires=%d last_seen=%d", now, expires, lastSeen)
		}
		if lastSeen == 0 && now < expires && !live {
			t.Fatalf("pre-v44 sentinel (last_seen=0) must live until absolute expiry: now=%d expires=%d", now, expires)
		}
		if lastSeen != 0 && now >= lastSeen && now-lastSeen > sessionIdleTimeoutMs && live {
			t.Fatalf("live past idle timeout: now=%d last_seen=%d", now, lastSeen)
		}
		if lastSeen != 0 && now < expires && now >= lastSeen && now-lastSeen <= sessionIdleTimeoutMs && !live {
			t.Fatalf("killed inside idle window: now=%d expires=%d last_seen=%d", now, expires, lastSeen)
		}
		// Monotonicity: once dead for a fixed last_seen, later checks stay dead.
		if !live && lastSeen != 0 && now >= lastSeen {
			later := now + rapid.Int64Range(0, 1<<40).Draw(t, "later")
			if later >= lastSeen && sessionLive(later, expires, lastSeen) && later < expires {
				// Expiry is the only other gate; idle-dead must stay dead before it.
				t.Fatalf("session resurrected: now=%d later=%d expires=%d last_seen=%d", now, later, expires, lastSeen)
			}
		}
	})
}

func TestSessionShouldTouchProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := rapid.Int64Range(0, 1<<62).Draw(t, "now")
		lastSeen := rapid.Int64Range(0, 1<<62).Draw(t, "last_seen")
		touch := sessionShouldTouch(now, lastSeen)
		switch {
		case lastSeen == 0 && !touch:
			t.Fatal("unknown last_seen must be touched (establishes the idle baseline)")
		case lastSeen != 0 && now >= lastSeen && now-lastSeen > sessionTouchThrottleMs && !touch:
			t.Fatalf("stale last_seen not touched: now=%d last_seen=%d", now, lastSeen)
		case lastSeen != 0 && now >= lastSeen && now-lastSeen <= sessionTouchThrottleMs && touch:
			t.Fatalf("touch inside throttle window: now=%d last_seen=%d", now, lastSeen)
		case now < lastSeen && touch:
			t.Fatalf("future last_seen must not be touched (clock skew): now=%d last_seen=%d", now, lastSeen)
		}
	})
}

func idleTestUser(t *testing.T, s *Store) int64 {
	t.Helper()
	if err := s.CreateUserWithRole(context.Background(), "idle-user", "", RoleAdmin, "hash", 1); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := s.db.QueryRowContext(context.Background(),
		"select id from users where username = 'idle-user'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSessionIdleExpiryAndTouch(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	userID := idleTestUser(t, s)
	const t0 = int64(1_700_000_000_000)
	const expires = t0 + 30*24*3600*1000
	if err := s.CreateSession(ctx, "idle-hash", userID, t0, expires); err != nil {
		t.Fatal(err)
	}
	var lastSeen int64
	readLastSeen := func() int64 {
		t.Helper()
		if err := s.db.QueryRowContext(ctx,
			"select last_seen_at_ms from sessions where token_hash = 'idle-hash'").Scan(&lastSeen); err != nil {
			t.Fatal(err)
		}
		return lastSeen
	}
	if got := readLastSeen(); got != t0 {
		t.Fatalf("last_seen at creation = %d, want %d", got, t0)
	}
	// Inside the touch throttle: no write, still live.
	if _, err := s.SessionUser(ctx, "idle-hash", t0+60_000); err != nil {
		t.Fatal(err)
	}
	if got := readLastSeen(); got != t0 {
		t.Fatalf("last_seen inside throttle = %d, want %d (no write)", got, t0)
	}
	// After the throttle: touch slides last_seen.
	slideAt := t0 + sessionTouchThrottleMs + 1000
	if _, err := s.SessionUser(ctx, "idle-hash", slideAt); err != nil {
		t.Fatal(err)
	}
	if got := readLastSeen(); got != slideAt {
		t.Fatalf("last_seen after touch = %d, want %d", got, slideAt)
	}
	// Idle deadline is measured from the slid last_seen. (Checking via
	// SessionUser exactly at the boundary would itself slide it, so the
	// boundary-live assertion goes through the pure predicate.)
	if !sessionLive(slideAt+sessionIdleTimeoutMs, expires, slideAt) {
		t.Fatal("pure predicate: session should be live exactly at the idle boundary")
	}
	if _, err := s.SessionUser(ctx, "idle-hash", slideAt+sessionIdleTimeoutMs+1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("past idle boundary: err=%v, want ErrNotFound", err)
	}
	// Absolute expiry still wins over a fresh last_seen.
	if err := s.CreateSession(ctx, "absolute-hash", userID, expires-1000, expires); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionUser(ctx, "absolute-hash", expires); !errors.Is(err, ErrNotFound) {
		t.Fatalf("at absolute expiry: err=%v, want ErrNotFound", err)
	}
}

func TestUserSessionsOmitsIdleSessions(t *testing.T) {
	ctx := t.Context()
	s := openTemp(t)
	id := idleTestUser(t, s)
	const start = int64(1_700_000_000_000)
	const expires = start + 2*sessionIdleTimeoutMs
	if err := s.CreateSession(ctx, "idle", id, start, expires); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(ctx, "boundary", id, start+1, expires); err != nil {
		t.Fatal(err)
	}
	listed, err := s.UserSessions(ctx, id, start+sessionIdleTimeoutMs+1)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].TokenHash != "boundary" {
		t.Fatalf("sessions at idle cutoff: got %d, want the one still active", len(listed))
	}
}

func TestSessionIdleSentinelGracePeriod(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	userID := idleTestUser(t, s)
	// Simulate a pre-v44 session row: last_seen unknown (0), created long ago.
	if _, err := s.db.ExecContext(ctx,
		"insert into sessions (token_hash, user_id, expires_at_ms, created_at_ms, last_seen_at_ms) values ('sentinel-hash', ?, ?, 10, 0)",
		userID, int64(1_700_000_100_000)); err != nil {
		t.Fatal(err)
	}
	if id, err := s.SessionUser(ctx, "sentinel-hash", 1_700_000_050_000); id != userID || err != nil {
		t.Fatalf("sentinel session: user=%d err=%v, want live until absolute expiry", id, err)
	}
}
