package web

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"uppies/internal/identity"
	"uppies/internal/store"
)

// auditCapture is a mutex-guarded slog.Handler recording every event for
// assertions. httptest serves on goroutines, so it must be race-safe.
type auditCapture struct {
	mu      sync.Mutex
	records []map[string]any
}

func (c *auditCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *auditCapture) Handle(_ context.Context, r slog.Record) error {
	m := map[string]any{"msg": r.Message, "level": r.Level.String()}
	r.Attrs(func(a slog.Attr) bool { m[a.Key] = a.Value.Any(); return true })
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = append(c.records, m)
	return nil
}

func (c *auditCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *auditCapture) WithGroup(string) slog.Handler      { return c }

func (c *auditCapture) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = nil
}

func (c *auditCapture) find(event string) []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []map[string]any
	for _, r := range c.records {
		if r["event"] == event {
			out = append(out, r)
		}
	}
	return out
}

func (c *auditCapture) dump() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fmt.Sprint(c.records)
}

func newAuditSite(t *testing.T, options Options) (*site, *auditCapture) {
	t.Helper()
	capture := &auditCapture{}
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "uppies.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewWithOptions(st, slog.New(capture), func() {}, nil, options)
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
	s := &site{
		store:     st,
		server:    server,
		admin:     &http.Client{Jar: jar, CheckRedirect: noRedirect},
		anonymous: &http.Client{CheckRedirect: noRedirect},
	}
	resp := s.post(t, s.admin, "/admin/setup", url.Values{"username": {"may"}, "password": {"correct-horse-battery"}}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("setup: got status %d, want 303", resp.StatusCode)
	}
	capture.clear() // drop the setup event from the baseline
	return s, capture
}

func assertNoSecrets(t *testing.T, capture *auditCapture, secrets ...string) {
	t.Helper()
	dump := capture.dump()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(dump, secret) {
			t.Errorf("audit records leak secret %q", secret)
		}
	}
}

func TestAuthAuditLoginLogout(t *testing.T) {
	s, capture := newAuditSite(t, Options{})
	users, err := s.store.Users(context.Background())
	if err != nil || len(users) != 1 {
		t.Fatalf("users: %d err=%v", len(users), err)
	}
	adminID := users[0].ID

	bad := url.Values{"username": {"may"}, "password": {"wrong-password-value"}}
	if resp := s.post(t, s.anonymous, "/admin/login", bad, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad login: got %d, want 401", resp.StatusCode)
	}
	unknown := url.Values{"username": {"nobody"}, "password": {"wrong-password-value"}}
	if resp := s.post(t, s.anonymous, "/admin/login", unknown, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unknown login: got %d, want 401", resp.StatusCode)
	}
	logins := capture.find("login")
	if len(logins) != 2 {
		t.Fatalf("login events = %d, want 2: %v", len(logins), capture.dump())
	}
	if logins[0]["outcome"] != "failure" || logins[0]["reason"] != "bad_password" || logins[0]["actor_user_id"] != adminID {
		t.Errorf("bad-password event: %v", logins[0])
	}
	if logins[1]["reason"] != "unknown_user" {
		if _, hasActor := logins[1]["actor_user_id"]; hasActor {
			t.Errorf("unknown-user event must have no actor: %v", logins[1])
		}
	}

	good := url.Values{"username": {"may"}, "password": {"correct-horse-battery"}}
	s.post(t, s.anonymous, "/admin/login", good, nil)
	logins = capture.find("login")
	last := logins[len(logins)-1]
	if last["outcome"] != "success" || last["actor_user_id"] != adminID {
		t.Errorf("success event: %v", last)
	}
	if last["client_ip"] == nil || last["client_ip"] == "" {
		t.Errorf("success event missing client_ip: %v", last)
	}

	s.post(t, s.admin, "/admin/logout", url.Values{}, nil)
	logouts := capture.find("logout")
	if len(logouts) != 1 || logouts[0]["outcome"] != "success" || logouts[0]["actor_user_id"] != adminID {
		t.Errorf("logout events: %v", logouts)
	}
	assertNoSecrets(t, capture, "wrong-password-value", "correct-horse-battery")
}

func TestAuthAuditLoginThrottled(t *testing.T) {
	s, capture := newAuditSite(t, Options{})
	bad := url.Values{"username": {"may"}, "password": {"wrong-password-value"}}
	for i := 0; i < maxLoginFailures; i++ {
		s.post(t, s.anonymous, "/admin/login", bad, nil)
	}
	capture.clear()
	good := url.Values{"username": {"may"}, "password": {"correct-horse-battery"}}
	if resp := s.post(t, s.anonymous, "/admin/login", good, nil); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("throttled login: got %d, want 429", resp.StatusCode)
	}
	events := capture.find("login")
	if len(events) != 1 || events[0]["outcome"] != "throttled" || events[0]["reason"] != "rate_limited" {
		t.Errorf("throttled events: %v", capture.dump())
	}
}

func TestAuthAuditPasswordChangeAndTokens(t *testing.T) {
	s, capture := newAuditSite(t, Options{})
	users, err := s.store.Users(context.Background())
	if err != nil || len(users) != 1 {
		t.Fatalf("users: %d err=%v", len(users), err)
	}
	adminID := users[0].ID

	wrong := url.Values{"current": {"not-my-password"}, "new": {"another-long-password"}, "confirmation": {"another-long-password"}}
	s.post(t, s.admin, "/admin/profile/password", wrong, nil)
	right := url.Values{"current": {"correct-horse-battery"}, "new": {"another-long-password"}, "confirmation": {"another-long-password"}}
	if resp := s.post(t, s.admin, "/admin/profile/password", right, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("change password: got %d, want 303", resp.StatusCode)
	}
	changes := capture.find("password_change")
	if len(changes) != 2 || changes[0]["outcome"] != "failure" || changes[0]["reason"] != "current_password_mismatch" ||
		changes[1]["outcome"] != "success" || changes[1]["actor_user_id"] != adminID {
		t.Errorf("password_change events: %v", changes)
	}

	// Restore the original password so token helpers keep working, then
	// exercise the API-token lifecycle.
	back := url.Values{"current": {"another-long-password"}, "new": {"correct-horse-battery"}, "confirmation": {"correct-horse-battery"}}
	s.post(t, s.admin, "/admin/profile/password", back, nil)
	capture.clear()
	secret := createAPIToken(t, s, monitorsRead)
	created := capture.find("api_token_created")
	if len(created) != 1 || created[0]["outcome"] != "success" || created[0]["actor_user_id"] != adminID {
		t.Errorf("api_token_created events: %v", created)
	}
	tokens, err := s.store.APITokens(context.Background())
	if err != nil || len(tokens) != 1 {
		t.Fatalf("tokens: %d err=%v", len(tokens), err)
	}
	tokenID := tokens[0].ID
	s.post(t, s.admin, fmt.Sprintf("/admin/api-tokens/%d/permissions", tokenID),
		url.Values{"permission": {monitorsRead, monitorsCreate}, "current": {"correct-horse-battery"}}, nil)
	updated := capture.find("api_token_permissions_updated")
	if len(updated) != 1 || updated[0]["token_id"] != tokenID {
		t.Errorf("api_token_permissions_updated events: %v", updated)
	}
	s.post(t, s.admin, fmt.Sprintf("/admin/api-tokens/%d/revoke", tokenID), url.Values{"current": {"correct-horse-battery"}}, nil)
	revoked := capture.find("api_token_revoked")
	if len(revoked) != 1 || revoked[0]["token_id"] != tokenID || revoked[0]["actor_user_id"] != adminID {
		t.Errorf("api_token_revoked events: %v", revoked)
	}
	assertNoSecrets(t, capture, "correct-horse-battery", "another-long-password", secret)
}

func TestAuthAuditOIDCLogin(t *testing.T) {
	provider := &fakeOIDCProvider{
		identity: identity.Identity{
			Issuer: "https://idp.example.test", Subject: "user-123",
			Email: "may@example.test", EmailVerified: true, AuthTime: time.Now().Unix(),
		},
		code: "auth-code",
	}
	options := Options{OIDC: provider}
	s, capture := newAuditSite(t, options)
	setOIDCAllowedDomains(t, s, "example.test")
	userID, _, err := s.store.UserPasswordHash(context.Background(), "may")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.LinkOIDCIdentity(context.Background(), userID,
		provider.identity.Issuer, provider.identity.Subject, provider.identity.Email, 1); err != nil {
		t.Fatal(err)
	}
	browser := newOIDCBrowser(t)
	if resp := s.post(t, browser, "/auth/oidc/start", url.Values{}, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("OIDC start: got %d, want 303", resp.StatusCode)
	}
	capture.clear()
	callbackURL := s.server.URL + "/auth/oidc/callback?code=auth-code&state=" + url.QueryEscape(provider.state)
	callback, err := browser.Get(callbackURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := callback.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if callback.StatusCode != http.StatusFound || callback.Header.Get("Location") != "/overview" {
		t.Fatalf("OIDC callback: got %d to %q, want 302 to /overview", callback.StatusCode, callback.Header.Get("Location"))
	}
	logins := capture.find("oidc_login")
	if len(logins) != 1 || logins[0]["outcome"] != "success" || logins[0]["actor_user_id"] != userID {
		t.Errorf("oidc_login events: %v", capture.dump())
	}
	if len(logins) == 1 && logins[0]["oidc_issuer"] != provider.identity.Issuer {
		t.Errorf("oidc_login issuer: %v", logins[0])
	}
	assertNoSecrets(t, capture, provider.state, "auth-code", provider.verifier)
}

func TestAuthAuditAPIFailures(t *testing.T) {
	s, capture := newAuditSite(t, Options{})
	req, err := http.NewRequest(http.MethodGet, s.server.URL+"/api/v1/monitors", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.anonymous.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no-token API: got %d, want 401", resp.StatusCode)
	}
	events := capture.find("api_auth")
	if len(events) != 1 || events[0]["outcome"] != "failure" || events[0]["reason"] != "missing_or_malformed_token" {
		t.Errorf("api_auth events: %v", capture.dump())
	}
}
