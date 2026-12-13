package web

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"

	"pgregory.net/rapid"
	"uppies/internal/identity"
	"uppies/internal/store"
)

type fakeOIDCProvider struct {
	identity identity.Identity
	state    string
	nonce    string
	verifier string
	code     string
	calls    int
	err      error
}

func (p *fakeOIDCProvider) Issuer() string { return p.identity.Issuer }

func (p *fakeOIDCProvider) AuthorizationURL(_ context.Context, state, nonce, verifier string) (string, error) {
	p.state, p.nonce, p.verifier = state, nonce, verifier
	sum := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
	}
	return "https://idp.example.test/authorize?" + query.Encode(), nil
}

func (p *fakeOIDCProvider) Authenticate(_ context.Context, code, verifier, nonce string) (identity.Identity, error) {
	p.calls++
	if p.err != nil {
		return identity.Identity{}, p.err
	}
	if code != p.code || verifier != p.verifier || nonce != p.nonce {
		return identity.Identity{}, errors.New("unexpected OIDC transaction")
	}
	return p.identity, nil
}

func newOIDCBrowser(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar, CheckRedirect: noRedirect}
}

func setOIDCAllowedDomains(t *testing.T, s *site, domains string) {
	t.Helper()
	settings, err := s.store.Instance(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	settings.OIDCAllowedDomains = domains
	if err := s.store.SaveInstance(context.Background(), settings); err != nil {
		t.Fatal(err)
	}
}

func TestOIDCLoginUsesLinkedIdentityAndOneTimeState(t *testing.T) {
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
	browser := newOIDCBrowser(t)

	resp := s.post(t, browser, "/auth/oidc/start", url.Values{}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("OIDC start: got %d, want 303", resp.StatusCode)
	}
	authorization, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if authorization.Host != "idp.example.test" ||
		authorization.Query().Get("state") != provider.state ||
		authorization.Query().Get("nonce") != provider.nonce ||
		authorization.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("authorization URL missing state/nonce/PKCE: %s", authorization)
	}
	if len(provider.state) != 43 || len(provider.nonce) != 43 || len(provider.verifier) != 43 {
		t.Fatal("OIDC transaction values must be independently generated 32-byte URL-safe tokens")
	}

	stateCookie := browser.Jar.Cookies(mustURL(t, s.server.URL+"/auth/oidc/callback"))
	if len(stateCookie) != 1 || stateCookie[0].Name != oidcStateCookie {
		t.Fatalf("OIDC state cookie: %+v", stateCookie)
	}

	callbackURL := s.server.URL + "/auth/oidc/callback?code=auth-code&state=" + url.QueryEscape(provider.state)
	callback, err := browser.Get(callbackURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := callback.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if callback.StatusCode != http.StatusSeeOther || callback.Header.Get("Location") != "/admin" {
		t.Fatalf("OIDC callback: got %d to %q, want 303 to /admin", callback.StatusCode, callback.Header.Get("Location"))
	}
	if provider.calls != 1 {
		t.Fatalf("provider authenticate called %d times, want 1", provider.calls)
	}
	if status, _ := s.get(t, browser, "/admin"); status != http.StatusOK {
		t.Fatalf("OIDC session did not authorize admin route: got %d", status)
	}

	callback, err = browser.Get(callbackURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := callback.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if callback.StatusCode != http.StatusSeeOther || callback.Header.Get("Location") != "/admin/login?oidc=failed" {
		t.Fatalf("replayed callback: got %d to %q", callback.StatusCode, callback.Header.Get("Location"))
	}
	if provider.calls != 1 {
		t.Fatalf("replayed callback reached provider %d times, want 1", provider.calls)
	}
}

func TestOIDCLoginDoesNotProvisionUnlinkedIdentities(t *testing.T) {
	provider := &fakeOIDCProvider{
		identity: identity.Identity{Issuer: "https://idp.example.test", Subject: "unknown-user"},
		code:     "auth-code",
	}
	provider.identity.Email, provider.identity.EmailVerified = "unknown@example.test", true
	s := newSiteWithOIDC(t, provider)
	setOIDCAllowedDomains(t, s, "example.test")
	browser := newOIDCBrowser(t)
	resp := s.post(t, browser, "/auth/oidc/start", url.Values{}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("OIDC start: got %d, want 303", resp.StatusCode)
	}
	callback, err := browser.Get(s.server.URL + "/auth/oidc/callback?code=auth-code&state=" + url.QueryEscape(provider.state))
	if err != nil {
		t.Fatal(err)
	}
	if err := callback.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if callback.StatusCode != http.StatusSeeOther || callback.Header.Get("Location") != "/admin/login?oidc=unlinked" {
		t.Fatalf("unlinked callback: got %d to %q", callback.StatusCode, callback.Header.Get("Location"))
	}
	if _, err := s.store.OIDCUser(context.Background(), provider.identity.Issuer, provider.identity.Subject); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unlinked login provisioned an account: %v", err)
	}
	if status, _ := s.get(t, browser, "/admin"); status != http.StatusSeeOther {
		t.Fatalf("unlinked identity received an admin session: %d", status)
	}
}

func TestOIDCStartIsRateLimitedByClientAddress(t *testing.T) {
	provider := &fakeOIDCProvider{
		identity: identity.Identity{Issuer: "https://idp.example.test", Subject: "user-123"},
	}
	s := newSiteWithOIDC(t, provider)
	for attempt := 1; attempt <= maxOIDCStarts; attempt++ {
		resp := s.post(t, s.anonymous, "/auth/oidc/start", url.Values{}, nil)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("OIDC start %d: got %d, want 303", attempt, resp.StatusCode)
		}
	}
	resp := s.post(t, s.anonymous, "/auth/oidc/start", url.Values{}, nil)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "300" {
		t.Fatalf("OIDC start after limit: got %d with Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
}

func TestOIDCLinkRequiresLocalSessionAndCanBeRemoved(t *testing.T) {
	provider := &fakeOIDCProvider{
		identity: identity.Identity{
			Issuer: "https://idp.example.test", Subject: "may",
			Email: "may@example.test", EmailVerified: true,
		},
		code: "auth-code",
	}
	s := newSiteWithOIDC(t, provider)
	setOIDCAllowedDomains(t, s, "example.test")
	if resp := s.post(t, s.anonymous, "/admin/auth/oidc/link", url.Values{}, nil); resp.StatusCode != http.StatusSeeOther ||
		resp.Header.Get("Location") != "/admin/login" {
		t.Fatalf("anonymous identity link: got %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	resp := s.post(t, s.admin, "/admin/auth/oidc/link", url.Values{}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("identity link start: got %d", resp.StatusCode)
	}
	callback, err := s.admin.Get(s.server.URL + "/auth/oidc/callback?code=auth-code&state=" + url.QueryEscape(provider.state))
	if err != nil {
		t.Fatal(err)
	}
	if err := callback.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if callback.StatusCode != http.StatusSeeOther || callback.Header.Get("Location") != "/admin/users?done=oidc" {
		t.Fatalf("identity link callback: got %d to %q", callback.StatusCode, callback.Header.Get("Location"))
	}
	userID, _, err := s.store.UserPasswordHash(context.Background(), "may")
	if err != nil {
		t.Fatal(err)
	}
	if linkedUser, err := s.store.OIDCUser(context.Background(), provider.identity.Issuer, provider.identity.Subject); err != nil || linkedUser != userID {
		t.Fatalf("linked identity: user=%d err=%v, want %d", linkedUser, err, userID)
	}
	resp = s.post(t, s.admin, "/admin/auth/oidc/unlink", url.Values{
		"issuer":  {provider.identity.Issuer},
		"subject": {provider.identity.Subject},
	}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/admin/users?done=oidc-unlinked" {
		t.Fatalf("identity unlink: got %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, err := s.store.OIDCUser(context.Background(), provider.identity.Issuer, provider.identity.Subject); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unlinked identity lookup: %v", err)
	}
}

func TestOIDCLinkRequiresVerifiedEmailAtAnAllowedDomain(t *testing.T) {
	for _, test := range []struct {
		name     string
		email    string
		verified bool
	}{
		{name: "outside domain", email: "may@outside.test", verified: true},
		{name: "unverified email", email: "may@example.test", verified: false},
		{name: "missing email"},
	} {
		t.Run(test.name, func(t *testing.T) {
			provider := &fakeOIDCProvider{
				identity: identity.Identity{
					Issuer: "https://idp.example.test", Subject: "candidate",
					Email: test.email, EmailVerified: test.verified,
				},
				code: "auth-code",
			}
			s := newSiteWithOIDC(t, provider)
			setOIDCAllowedDomains(t, s, "example.test")

			resp := s.post(t, s.admin, "/admin/auth/oidc/link", url.Values{}, nil)
			if resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("identity link start: got %d", resp.StatusCode)
			}
			callback, err := s.admin.Get(s.server.URL + "/auth/oidc/callback?code=auth-code&state=" + url.QueryEscape(provider.state))
			if err != nil {
				t.Fatal(err)
			}
			if err := callback.Body.Close(); err != nil {
				t.Fatal(err)
			}
			if callback.StatusCode != http.StatusSeeOther || callback.Header.Get("Location") != "/admin/users?oidc=domain" {
				t.Fatalf("disallowed identity link: got %d to %q", callback.StatusCode, callback.Header.Get("Location"))
			}
			if _, err := s.store.OIDCUser(context.Background(), provider.identity.Issuer, provider.identity.Subject); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("disallowed identity was linked: %v", err)
			}
		})
	}
}

func TestOIDCLoginRechecksTheCurrentVerifiedEmailDomain(t *testing.T) {
	provider := &fakeOIDCProvider{
		identity: identity.Identity{
			Issuer: "https://idp.example.test", Subject: "may",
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
	provider.identity.Email = "may@outside.test"
	browser := newOIDCBrowser(t)
	resp := s.post(t, browser, "/auth/oidc/start", url.Values{}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("OIDC start: got %d", resp.StatusCode)
	}
	callback, err := browser.Get(s.server.URL + "/auth/oidc/callback?code=auth-code&state=" + url.QueryEscape(provider.state))
	if err != nil {
		t.Fatal(err)
	}
	if err := callback.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if callback.StatusCode != http.StatusSeeOther || callback.Header.Get("Location") != "/admin/login?oidc=domain" {
		t.Fatalf("login outside current allowed domain: got %d to %q", callback.StatusCode, callback.Header.Get("Location"))
	}
	if status, _ := s.get(t, browser, "/admin"); status != http.StatusSeeOther {
		t.Fatalf("disallowed domain received an admin session: %d", status)
	}
}

func TestOIDCAllowedDomainsEnvironmentOverridesInstanceSetting(t *testing.T) {
	provider := &fakeOIDCProvider{
		identity: identity.Identity{
			Issuer: "https://idp.example.test", Subject: "may",
			Email: "may@uppies.dev", EmailVerified: true,
		},
		code: "auth-code",
	}
	s := newSiteWithOptions(t, Options{
		OIDC: provider, OIDCAllowedDomains: "uppies.dev,uppies.com",
	})
	setOIDCAllowedDomains(t, s, "blocked.test")
	userID, _, err := s.store.UserPasswordHash(context.Background(), "may")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.LinkOIDCIdentity(context.Background(), userID,
		provider.identity.Issuer, provider.identity.Subject, provider.identity.Email, 1); err != nil {
		t.Fatal(err)
	}

	browser := newOIDCBrowser(t)
	resp := s.post(t, browser, "/auth/oidc/start", url.Values{}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("OIDC start: got %d", resp.StatusCode)
	}
	callback, err := browser.Get(s.server.URL + "/auth/oidc/callback?code=auth-code&state=" + url.QueryEscape(provider.state))
	if err != nil {
		t.Fatal(err)
	}
	if err := callback.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if callback.StatusCode != http.StatusSeeOther || callback.Header.Get("Location") != "/admin" {
		t.Fatalf("environment allowlist was not applied: got %d to %q", callback.StatusCode, callback.Header.Get("Location"))
	}

	_, page := s.get(t, s.admin, "/admin/instance")
	if !strings.Contains(page, `readonly aria-describedby="oidc-domains-hint"`) ||
		!strings.Contains(page, "uppies.com\nuppies.dev") {
		t.Fatalf("environment allowlist is not displayed read-only: %q", page)
	}
	s.post(t, s.admin, "/admin/instance", url.Values{
		"name":                 {"uppies"},
		"oidc_allowed_domains": {"attacker.test"},
	}, nil)
	settings, err := s.store.Instance(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if settings.OIDCAllowedDomains != "blocked.test" {
		t.Fatalf("environment override changed the database setting to %q", settings.OIDCAllowedDomains)
	}
}

func TestSafeLocalRedirectRejectsExternalAndMalformedTargets(t *testing.T) {
	for _, target := range []string{
		"https://evil.example/", "//evil.example/", "///evil.example/",
		"/%2f%2fevil.example/", "/\\evil.example/", "/%5cevil.example/",
		"/admin\r\nLocation: https://evil.example/",
	} {
		if got := safeLocalRedirect(target); got != "/admin" {
			t.Errorf("safeLocalRedirect(%q) = %q, want /admin", target, got)
		}
	}
	if got := safeLocalRedirect("/admin/monitors?state=down"); got != "/admin/monitors?state=down" {
		t.Errorf("safe local target changed: %q", got)
	}
}

func TestSafeLocalRedirectProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		target := rapid.String().Draw(t, "target")
		got := safeLocalRedirect(target)
		if got == "/admin" {
			return
		}
		u, err := url.ParseRequestURI(got)
		if err != nil {
			t.Fatalf("returned invalid URI %q: %v", got, err)
		}
		if u.IsAbs() || u.Host != "" || u.User != nil ||
			!strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") ||
			strings.ContainsAny(got, "\r\n\\") {
			t.Fatalf("returned non-local redirect target %q", got)
		}
	})
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
