package web

import (
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestAttemptLimiterSaturationProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		const limit = 3
		const maxClients = 8
		l := &attemptLimiter{attempts: make(map[string][]time.Time), limit: limit, maxClients: maxClients}
		now := time.Unix(1_700_000_000, 0)
		keys := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
		ops := rapid.SliceOfN(rapid.IntRange(0, 3), 1, 200).Draw(t, "ops")
		for _, op := range ops {
			key := keys[rapid.IntRange(0, len(keys)-1).Draw(t, "key")]
			switch op {
			case 0:
				l.recordAttempt(key, now)
			case 1:
				l.allowAttempt(key, now)
			case 2:
				l.reset(key)
			case 3:
				now = now.Add(time.Duration(rapid.IntRange(0, 30).Draw(t, "advance")) * time.Second)
			}
			if len(l.attempts) > maxClients {
				t.Fatalf("limiter tracks %d clients, cap is %d", len(l.attempts), maxClients)
			}
			for k := range l.attempts {
				if n := len(l.recent(k, now)); n > limit {
					t.Fatalf("key %q has %d recent attempts, limit %d", k, n, limit)
				}
			}
		}
	})
}

func TestAttemptLimiterEvictionNeverUnblocksHotClient(t *testing.T) {
	l := &attemptLimiter{attempts: make(map[string][]time.Time), limit: 2, maxClients: 2}
	now := time.Unix(1_700_000_000, 0)
	l.recordAttempt("hot", now)
	l.recordAttempt("hot", now)
	l.recordAttempt("other", now)
	if !l.blocked("hot", now) {
		t.Fatal("hot client should be blocked at limit")
	}
	// A flood of fresh keys must not clear the hot client's state.
	for i := 0; i < 50; i++ {
		l.recordAttempt(fmt.Sprintf("flood-%d", i), now)
	}
	if !l.blocked("hot", now) {
		t.Fatal("hot client was unblocked by flooding the limiter")
	}
	if len(l.attempts) > 2 {
		t.Fatalf("limiter grew beyond cap: %d keys", len(l.attempts))
	}
	// New keys fail closed while the map is full of live entries.
	if l.allowAttempt("brand-new", now) {
		t.Fatal("new key must fail closed while limiter is saturated with live keys")
	}
	// Once the window passes, expired entries are evictable.
	later := now.Add(loginAttemptWindow + time.Second)
	l.recordAttempt("brand-new", later)
	if l.blocked("brand-new", later) {
		t.Fatal("new key should be tracked after expired entries were evicted")
	}
	if l.blocked("hot", later) {
		t.Fatal("hot client should be free after the window passed")
	}
}

func TestAttemptLimiterResetAndWindowExpiry(t *testing.T) {
	l := newAttemptLimiter(2)
	now := time.Unix(1_700_000_000, 0)
	l.recordAttempt("k", now)
	l.recordAttempt("k", now)
	if !l.blocked("k", now) {
		t.Fatal("should be blocked at limit")
	}
	l.reset("k")
	if l.blocked("k", now) {
		t.Fatal("reset must clear the key")
	}
	l.recordAttempt("k", now)
	l.recordAttempt("k", now)
	if !l.blocked("k", now.Add(loginAttemptWindow-time.Second)) {
		t.Fatal("should still be blocked inside the window")
	}
	if l.blocked("k", now.Add(loginAttemptWindow)) {
		t.Fatal("should be free once the window has passed")
	}
}
