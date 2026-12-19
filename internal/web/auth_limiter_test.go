package web

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"pgregory.net/rapid"

	"uppies/internal/store"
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

func TestPersistedAccountLockoutSurvivesServerRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "uppies.db")
	st, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.CreateUserWithRole(ctx, "may", "", store.RoleAdmin, hashPassword("correct-horse-battery"), 1); err != nil {
		t.Fatal(err)
	}
	const wrongPassword = "wrong-password-value"
	serverFor := func(srv *Server) *httptest.Server {
		handler, err := srv.Handler()
		if err != nil {
			t.Fatal(err)
		}
		s := httptest.NewServer(handler)
		t.Cleanup(s.Close)
		return s
	}
	post := func(base, password string) int {
		resp, err := http.PostForm(base+"/admin/login", url.Values{
			"username": {"may"}, "password": {password},
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	srv1, err := NewWithOptions(st, slog.New(slog.NewTextHandler(io.Discard, nil)), func() {}, nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	s1 := serverFor(srv1)
	for i := 0; i < maxLoginFailures; i++ {
		if code := post(s1.URL, wrongPassword); code != http.StatusUnauthorized {
			t.Fatalf("wrong login %d: got %d, want 401", i+1, code)
		}
	}
	if code := post(s1.URL, "correct-horse-battery"); code != http.StatusTooManyRequests {
		t.Fatalf("locked login: got %d, want 429", code)
	}
	// A fresh server over the same store (restart) still blocks: the
	// account counter is persisted, not just in memory.
	srv2, err := NewWithOptions(st, slog.New(slog.NewTextHandler(io.Discard, nil)), func() {}, nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	s2 := serverFor(srv2)
	if code := post(s2.URL, "correct-horse-battery"); code != http.StatusTooManyRequests {
		t.Fatalf("login after restart: got %d, want 429 from persisted counter", code)
	}
}
