package web

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"testing"
	"time"

	"uppies/internal/identity"
	"uppies/internal/store"
)

func rawSessionClient(t *testing.T, s *site, userID int64) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	raw := rand.Text()
	now := time.Now()
	if err := s.store.CreateSession(context.Background(), hashToken(raw), userID, now.UnixMilli(), now.Add(30*24*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	jar.SetCookies(mustURL(t, s.server.URL+"/"), []*http.Cookie{{Name: sessionCookie, Value: raw}})
	return &http.Client{Jar: jar, CheckRedirect: noRedirect}
}

func callbackState(t *testing.T, location string) string {
	t.Helper()
	u, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "idp.example.test" {
		t.Fatalf("expected redirect to the IdP, got %q", location)
	}
	state := u.Query().Get("state")
	if state == "" {
		t.Fatalf("authorization redirect has no state: %q", location)
	}
	return state
}

func TestSSOOnlyUnlinkViaIdPRreauthentication(t *testing.T) {
	provider := &fakeOIDCProvider{
		identity: identity.Identity{
			Issuer: "https://idp.example.test", Subject: "subject-1",
			Email: "may@other.test", EmailVerified: false,
		},
		code: "auth-code",
	}
	s := newSiteWithOIDC(t, provider)
	ctx := context.Background()
	now := time.Now().UnixMilli()
	userID, err := s.store.CreateOIDCUser(ctx, "may@other.test", "https://idp.example.test", "subject-1", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.LinkOIDCIdentity(ctx, userID, "https://second.example.test", "subject-2", "", now); err != nil {
		t.Fatal(err)
	}
	client := rawSessionClient(t, s, userID)

	resp := s.post(t, client, "/admin/auth/oidc/unlink", url.Values{
		"issuer": {"https://idp.example.test"}, "subject": {"subject-1"},
	}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("SSO-only unlink start: got %d, want 303 to the IdP", resp.StatusCode)
	}
	state := callbackState(t, resp.Header.Get("Location"))
	callback, err := client.Get(s.server.URL + "/auth/oidc/callback?code=auth-code&state=" + url.QueryEscape(state))
	if err != nil {
		t.Fatal(err)
	}
	_ = callback.Body.Close()
	if callback.StatusCode != http.StatusFound || callback.Header.Get("Location") != "/viewer/profile?done=deleted" {
		t.Fatalf("unlink callback: got %d to %q, want 302 to /viewer/profile?done=deleted", callback.StatusCode, callback.Header.Get("Location"))
	}
	if _, err := s.store.OIDCUser(ctx, "https://idp.example.test", "subject-1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unlinked identity lookup: err=%v, want ErrNotFound", err)
	}
	if got, err := s.store.OIDCUser(ctx, "https://second.example.test", "subject-2"); err != nil || got != userID {
		t.Fatalf("remaining identity: user=%d err=%v, want %d", got, err, userID)
	}
}

func TestSSOOnlyAdminStepUpForTokenCreate(t *testing.T) {
	provider := &fakeOIDCProvider{
		identity: identity.Identity{
			Issuer: "https://idp.example.test", Subject: "admin-subject",
			Email: "boss@example.test", EmailVerified: true,
		},
		code: "auth-code",
	}
	s := newSiteWithOIDC(t, provider)
	ctx := context.Background()
	now := time.Now().UnixMilli()
	userID, err := s.store.CreateOIDCUser(ctx, "boss@example.test", "https://idp.example.test", "admin-subject", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.UpdateUser(ctx, userID, "boss@example.test", "boss@example.test", store.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	client := rawSessionClient(t, s, userID)
	form := url.Values{"name": {"CI"}, "lifetime": {"30"}, "permission": {"monitors:read"}}

	// Without a step-up proof the create diverts to the IdP.
	resp := s.post(t, client, "/admin/api-tokens", form, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("SSO-only token create: got %d, want 303 to the IdP step-up", resp.StatusCode)
	}
	state := callbackState(t, resp.Header.Get("Location"))
	callback, err := client.Get(s.server.URL + "/auth/oidc/callback?code=auth-code&state=" + url.QueryEscape(state))
	if err != nil {
		t.Fatal(err)
	}
	_ = callback.Body.Close()
	if callback.StatusCode != http.StatusFound || callback.Header.Get("Location") != "/admin/api-tokens" {
		t.Fatalf("step-up callback: got %d to %q, want 302 back to /admin/api-tokens", callback.StatusCode, callback.Header.Get("Location"))
	}
	// Resubmitting with the step-up cookie mints the token.
	resp = s.post(t, client, "/admin/api-tokens", form, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("token create after step-up: got %d, want 201", resp.StatusCode)
	}
	// The proof is single-use: the next create diverts again.
	resp = s.post(t, client, "/admin/api-tokens", form, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("second token create: got %d, want 303 to the IdP again (step-up consumed)", resp.StatusCode)
	}
	if tokens, err := s.store.APITokens(ctx); err != nil || len(tokens) != 1 {
		t.Fatalf("tokens: %d err=%v, want exactly 1", len(tokens), err)
	}
}

func TestOIDCAdminLoginRequiresFreshAuthTime(t *testing.T) {
	provider := &fakeOIDCProvider{
		identity: identity.Identity{
			Issuer: "https://idp.example.test", Subject: "user-123",
			Email: "may@example.test", EmailVerified: true,
		},
		code: "auth-code",
	}
	s := newSiteWithOIDC(t, provider)
	setOIDCAllowedDomains(t, s, "example.test")
	userID, _, err := s.store.UserPasswordHash(context.Background(), "may")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.LinkOIDCIdentity(context.Background(), userID,
		provider.identity.Issuer, provider.identity.Subject, provider.identity.Email, 1); err != nil {
		t.Fatal(err)
	}
	loginWithAuthTime := func(authTime int64) *http.Response {
		provider.identity.AuthTime = authTime
		browser := newOIDCBrowser(t)
		resp := s.post(t, browser, "/auth/oidc/start", url.Values{}, nil)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("OIDC start: got %d", resp.StatusCode)
		}
		callback, err := browser.Get(s.server.URL + "/auth/oidc/callback?code=auth-code&state=" + url.QueryEscape(provider.state))
		if err != nil {
			t.Fatal(err)
		}
		_ = callback.Body.Close()
		return callback
	}
	// Stale IdP authentication must not enter the admin interface.
	callback := loginWithAuthTime(time.Now().Add(-2 * time.Hour).Unix())
	if callback.StatusCode != http.StatusFound || callback.Header.Get("Location") != "/admin/login?oidc=failed" {
		t.Fatalf("stale auth_time admin login: got %d to %q, want failed redirect", callback.StatusCode, callback.Header.Get("Location"))
	}
	// Missing auth_time is equally stale for admins.
	callback = loginWithAuthTime(0)
	if callback.StatusCode != http.StatusFound || callback.Header.Get("Location") != "/admin/login?oidc=failed" {
		t.Fatalf("missing auth_time admin login: got %d to %q, want 302 to login", callback.StatusCode, callback.Header.Get("Location"))
	}
	// Fresh authentication passes.
	callback = loginWithAuthTime(time.Now().Unix())
	if callback.StatusCode != http.StatusFound || callback.Header.Get("Location") != "/overview" {
		t.Fatalf("fresh auth_time admin login: got %d to %q, want /overview", callback.StatusCode, callback.Header.Get("Location"))
	}
}
