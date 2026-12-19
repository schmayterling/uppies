package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"pgregory.net/rapid"
)

func TestShouldRecordLastUsedProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := rapid.Int64Range(0, 1<<62).Draw(t, "now")
		lastUsed := rapid.Int64Range(0, 1<<62).Draw(t, "last_used")
		got := shouldRecordLastUsed(now, lastUsed)
		switch {
		case lastUsed == 0 && !got:
			t.Fatal("never-used token must record on first allowed use")
		case lastUsed != 0 && now >= lastUsed && now-lastUsed > apiTokenLastUsedThrottleMs && !got:
			t.Fatalf("stale last_used not recorded: now=%d last_used=%d", now, lastUsed)
		case lastUsed != 0 && now >= lastUsed && now-lastUsed <= apiTokenLastUsedThrottleMs && got:
			t.Fatalf("record inside throttle window: now=%d last_used=%d", now, lastUsed)
		case now < lastUsed && got:
			t.Fatalf("future last_used must not be rewritten (clock skew): now=%d last_used=%d", now, lastUsed)
		}
	})
}

func TestAPITokenLastUsedTracking(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.CreateUser(ctx, "owner", "fixture", 1); err != nil {
		t.Fatal(err)
	}
	userID, _, err := s.UserPasswordHash(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("raw-token"))
	hash := hex.EncodeToString(sum[:])
	const day = int64(24 * 3600 * 1000)
	const t0 = int64(1_700_000_000_000)
	if err := s.CreateAPIToken(ctx, userID, "ci", hash, t0, t0+365*day, []string{"monitors:read"}); err != nil {
		t.Fatal(err)
	}
	lastUsed := func() int64 {
		t.Helper()
		tokens, err := s.APITokens(ctx)
		if err != nil || len(tokens) != 1 {
			t.Fatalf("tokens: %d err=%v", len(tokens), err)
		}
		return tokens[0].LastUsedAtMs
	}
	if got := lastUsed(); got != 0 {
		t.Fatalf("fresh token last_used = %d, want 0 (never)", got)
	}
	// Denied permission must not count as use.
	if ok, err := s.APITokenAllows(ctx, hash, "monitors:update", t0+1000); ok || err != nil {
		t.Fatalf("denied: allowed=%v err=%v", ok, err)
	}
	if got := lastUsed(); got != 0 {
		t.Fatalf("denied call recorded last_used = %d, want 0", got)
	}
	// First allowed use records; repeats inside the throttle do not rewrite.
	if ok, err := s.APITokenAllows(ctx, hash, "monitors:read", t0+2000); !ok || err != nil {
		t.Fatalf("allowed: %v %v", ok, err)
	}
	if got := lastUsed(); got != t0+2000 {
		t.Fatalf("last_used after first use = %d, want %d", got, t0+2000)
	}
	if ok, err := s.APITokenAllows(ctx, hash, "monitors:read", t0+2000+30*60*1000); !ok || err != nil {
		t.Fatalf("allowed inside throttle: %v %v", ok, err)
	}
	if got := lastUsed(); got != t0+2000 {
		t.Fatalf("last_used inside throttle = %d, want unchanged %d", got, t0+2000)
	}
	// Past the throttle it slides again.
	again := t0 + 2000 + apiTokenLastUsedThrottleMs + 1000
	if ok, err := s.APITokenAllows(ctx, hash, "monitors:read", again); !ok || err != nil {
		t.Fatalf("allowed after throttle: %v %v", ok, err)
	}
	if got := lastUsed(); got != again {
		t.Fatalf("last_used after throttle = %d, want %d", got, again)
	}
	// The empty-permission fallback (405/404 pre-checks) is not recorded as use.
	if ok, err := s.APITokenAllows(ctx, hash, "", again+apiTokenLastUsedThrottleMs+1000); err != nil || ok {
		t.Fatalf("empty permission probe: allowed=%v err=%v, want false,nil (no such grant)", ok, err)
	}
	if got := lastUsed(); got != again {
		t.Fatalf("empty-permission probe recorded last_used = %d, want unchanged %d", got, again)
	}
}
