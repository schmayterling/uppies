package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"uppies/internal/store"
)

// newRawSite builds a server without bootstrapping the first admin, for
// setup-flow tests.
func newRawSite(t *testing.T, options Options) *site {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "uppies.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewWithOptions(st, slog.New(slog.NewTextHandler(io.Discard, nil)), func() {}, nil, options)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := srv.Handler()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(func() {
		server.Close()
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &site{
		store:     st,
		server:    server,
		admin:     &http.Client{Jar: jar, CheckRedirect: noRedirect},
		anonymous: &http.Client{CheckRedirect: noRedirect},
	}
}

func TestSetupTokenRequiredWhenConfigured(t *testing.T) {
	s := newRawSite(t, Options{SetupToken: "s3cret-setup-code-value"})
	ctx := context.Background()

	if status, body := s.get(t, s.anonymous, "/admin/setup"); status != http.StatusOK || !strings.Contains(body, `name="setup_token"`) {
		t.Fatalf("setup form: got %d, want 200 with setup_token field", status)
	}

	form := url.Values{"username": {"may"}, "password": {"correct-horse-battery"}}
	resp := s.post(t, s.admin, "/admin/setup", form, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("missing setup token: got %d, want 403", resp.StatusCode)
	}
	if exists, err := s.store.HasUsers(ctx); err != nil || exists {
		t.Fatalf("missing setup token created a user: exists=%v err=%v", exists, err)
	}

	form.Set("setup_token", "wrong-value")
	resp = s.post(t, s.admin, "/admin/setup", form, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong setup token: got %d, want 403", resp.StatusCode)
	}

	form.Set("setup_token", "s3cret-setup-code-value")
	resp = s.post(t, s.admin, "/admin/setup", form, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/overview" {
		t.Fatalf("correct setup token: got %d to %q, want 303 /overview", resp.StatusCode, resp.Header.Get("Location"))
	}
	if status, _ := s.get(t, s.admin, "/overview"); status != http.StatusOK {
		t.Fatalf("setup session: got %d, want 200", status)
	}

	// Once the first admin exists the setup door is closed entirely,
	// token or not.
	resp = s.post(t, s.admin, "/admin/setup", form, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/admin/login" {
		t.Fatalf("setup after creation: got %d to %q, want 303 /admin/login", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestSetupWithoutTokenKeepsCurrentFlow(t *testing.T) {
	s := newRawSite(t, Options{})
	if status, body := s.get(t, s.anonymous, "/admin/setup"); status != http.StatusOK || strings.Contains(body, `name="setup_token"`) {
		t.Fatalf("default setup form: got %d, must not contain a setup_token field", status)
	}
	form := url.Values{"username": {"may"}, "password": {"correct-horse-battery"}}
	if resp := s.post(t, s.anonymous, "/admin/setup", form, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("default setup: got %d, want 303", resp.StatusCode)
	}
}

func TestSetupTokenAttemptsAreThrottled(t *testing.T) {
	s := newRawSite(t, Options{SetupToken: "s3cret-setup-code-value"})
	form := url.Values{"username": {"may"}, "password": {"correct-horse-battery"}, "setup_token": {"wrong"}}
	for attempt := 1; attempt <= maxLoginFailures; attempt++ {
		if resp := s.post(t, s.anonymous, "/admin/setup", form, nil); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("bad setup token attempt %d: got %d, want 403", attempt, resp.StatusCode)
		}
	}
	form.Set("setup_token", "s3cret-setup-code-value")
	resp := s.post(t, s.anonymous, "/admin/setup", form, nil)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "300" {
		t.Fatalf("throttled setup: got %d Retry-After %q, want 429/300", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
}
