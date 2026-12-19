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
	"time"

	"pgregory.net/rapid"
	"uppies/internal/identity"
	"uppies/internal/store"
)

type fakeOIDCProvider struct {
	identity       identity.Identity
	state          string
	nonce          string
	verifier       string
	code           string
	calls          int
	reauthenticate bool
	err            error
}

func (p *fakeOIDCProvider) Issuer() string { return p.identity.Issuer }

func (p *fakeOIDCProvider) AuthorizationURL(_ context.Context, state, nonce, verifier string, reauthenticate bool) (string, error) {
	p.state, p.nonce, p.verifier = state, nonce, verifier
	p.reauthenticate = reauthenticate
	sum := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
	}
	if reauthenticate {
		query.Set("prompt", "login")
		query.Set("max_age", "0")
	}
	return "https://idp.example.test/authorize?" + query.Encode(), nil
}

func (p *fakeOIDCProvider) Authenticate(_ context.Context, code, verifier, nonce string, reauthenticate bool) (identity.Identity, error) {
	p.calls++
	if p.err != nil {
		return identity.Identity{}, p.err
	}
	if code != p.code || verifier != p.verifier || nonce != p.nonce || reauthenticate != p.reauthenticate {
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
			AuthTime: time.Now().Unix(),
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
	if callback.StatusCode != http.StatusSeeOther || callback.Header.Get("Location") != "/overview" {
		t.Fatalf("OIDC callback: got %d to %q, want 303 to /overview", callback.StatusCode, callback.Header.Get("Location"))
	}
	if provider.calls != 1 {
		t.Fatalf("provider authenticate called %d times, want 1", provider.calls)
	}
	if status, _ := s.get(t, browser, "/overview"); status != http.StatusOK {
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

func TestOIDCProvisionedAccountCanSignInWithAdminSetPassword(t *testing.T) {
	provider := &fakeOIDCProvider{
		identity: identity.Identity{
			Issuer: "https://idp.example.test", Subject: "new-user",
			Email: "newuser@example.test", EmailVerified: true,
		},
		code: "auth-code",
	}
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
	if callback.StatusCode != http.StatusSeeOther || callback.Header.Get("Location") != "/overview" {
		t.Fatalf("new identity callback: got %d to %q", callback.StatusCode, callback.Header.Get("Location"))
	}
	userID, err := s.store.OIDCUser(context.Background(), provider.identity.Issuer, provider.identity.Subject)
	if err != nil {
		t.Fatalf("new identity was not linked: %v", err)
	}
	if localID, _, err := s.store.UserPasswordHash(context.Background(), "may"); err != nil || localID == userID {
		t.Fatalf("new SSO account was merged with local account: local=%d sso=%d err=%v", localID, userID, err)
	}
	if ssoID, passwordHash, err := s.store.UserPasswordHash(context.Background(), provider.identity.Email); err != nil ||
		ssoID != userID || passwordHash != store.OIDCPasswordDisabledHash {
		t.Fatalf("new SSO user: id=%d hash=%q err=%v", ssoID, passwordHash, err)
	}
	if status, _ := s.get(t, browser, "/admin/monitors"); status != http.StatusOK {
		t.Fatalf("new SSO identity did not receive a session: %d", status)
	}
	_, profile := s.get(t, browser, "/viewer/profile")
	if !strings.Contains(profile, "this SSO-only account has no local password") ||
		strings.Contains(profile, `action="/admin/profile/password"`) {
		t.Fatalf("SSO-only account displayed local password controls: %q", profile)
	}
	if resp := s.post(t, browser, "/viewer/auth/oidc/unlink", url.Values{
		"issuer":  {provider.identity.Issuer},
		"subject": {provider.identity.Subject},
	}, nil); resp.StatusCode != http.StatusSeeOther ||
		resp.Header.Get("Location") != "/viewer/profile?oidc=last-login" {
		t.Fatalf("SSO-only account could unlink its last login: got %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, err := s.store.OIDCUser(context.Background(), provider.identity.Issuer, provider.identity.Subject); err != nil {
		t.Fatalf("SSO-only identity was unlinked: %v", err)
	}
	if resp := s.post(t, newOIDCBrowser(t), "/admin/login", url.Values{
		"username": {provider.identity.Email}, "password": {"correct-horse-battery"},
	}, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("new SSO account accepted a local password: %d", resp.StatusCode)
	}
	if resp := s.post(t, s.admin, "/admin/users/"+int64Path(userID)+"/password", url.Values{
		"password": {"admin-set-password"}, "confirmation": {"admin-set-password"}, "current": {"correct-horse-battery"},
	}, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("admin set SSO account password: got %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp := s.post(t, newOIDCBrowser(t), "/admin/login", url.Values{
		"username": {provider.identity.Email}, "password": {"wrong-admin-set-password"},
	}, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("SSO account accepted an incorrect admin-set password: %d", resp.StatusCode)
	}
	if client := loginUserForTest(t, s, provider.identity.Email, "admin-set-password"); client == nil {
		t.Fatal("sign in to SSO account with admin-set password failed")
	}
}

func TestOIDCLoginDoesNotProvisionWhenEmailIsNotAllowed(t *testing.T) {
	for _, test := range []struct {
		name     string
		domains  string
		email    string
		verified bool
	}{
		{name: "empty allowlist", email: "newuser@example.test", verified: true},
		{name: "outside domain", domains: "example.test", email: "newuser@outside.test", verified: true},
		{name: "unverified email", domains: "example.test", email: "newuser@example.test"},
	} {
		t.Run(test.name, func(t *testing.T) {
			provider := &fakeOIDCProvider{
				identity: identity.Identity{
					Issuer: "https://idp.example.test", Subject: "new-user",
					Email: test.email, EmailVerified: test.verified,
				},
				code: "auth-code",
			}
			s := newSiteWithOIDC(t, provider)
			setOIDCAllowedDomains(t, s, test.domains)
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
				t.Fatalf("disallowed identity callback: got %d to %q", callback.StatusCode, callback.Header.Get("Location"))
			}
			if _, err := s.store.OIDCUser(context.Background(), provider.identity.Issuer, provider.identity.Subject); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("disallowed identity was provisioned: %v", err)
			}
			if _, _, err := s.store.UserPasswordHash(context.Background(), test.email); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("disallowed email created an account: %v", err)
			}
		})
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

	resp := s.post(t, s.admin, "/admin/auth/oidc/link", url.Values{"current": {"correct-horse-battery"}}, nil)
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
	if callback.StatusCode != http.StatusSeeOther || callback.Header.Get("Location") != "/admin/profile?done=oidc" {
		t.Fatalf("identity link callback: got %d to %q", callback.StatusCode, callback.Header.Get("Location"))
	}
	userID, _, err := s.store.UserPasswordHash(context.Background(), "may")
	if err != nil {
		t.Fatal(err)
	}
	if linkedUser, err := s.store.OIDCUser(context.Background(), provider.identity.Issuer, provider.identity.Subject); err != nil || linkedUser != userID {
		t.Fatalf("linked identity: user=%d err=%v, want %d", linkedUser, err, userID)
	}
	// Unlink requires stepping up with the current password (AUTH-06).
	otherBrowser := loginUserForTest(t, s, "may", "correct-horse-battery")
	resp = s.post(t, s.admin, "/admin/auth/oidc/unlink", url.Values{
		"issuer":  {provider.identity.Issuer},
		"subject": {provider.identity.Subject},
		"current": {"not-my-password"},
	}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/admin/profile?oidc=password" {
		t.Fatalf("unlink with wrong current password: got %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if linkedUser, err := s.store.OIDCUser(context.Background(), provider.identity.Issuer, provider.identity.Subject); err != nil || linkedUser != userID {
		t.Fatalf("identity after refused unlink: user=%d err=%v, want still linked", linkedUser, err)
	}
	resp = s.post(t, s.admin, "/admin/auth/oidc/unlink", url.Values{
		"issuer":  {provider.identity.Issuer},
		"subject": {provider.identity.Subject},
		"current": {"correct-horse-battery"},
	}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/admin/profile?done=deleted" {
		t.Fatalf("identity unlink: got %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// The other browser's session was revoked by the unlink.
	if status, _ := s.get(t, otherBrowser, "/overview"); status != http.StatusSeeOther {
		t.Fatalf("other session after unlink: got %d, want 303 to login", status)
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

			resp := s.post(t, s.admin, "/admin/auth/oidc/link", url.Values{"current": {"correct-horse-battery"}}, nil)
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
			if callback.StatusCode != http.StatusSeeOther || callback.Header.Get("Location") != "/admin/profile?oidc=domain" {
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
	if status, _ := s.get(t, browser, "/overview"); status != http.StatusSeeOther {
		t.Fatalf("disallowed domain received an admin session: %d", status)
	}
}

func TestOIDCAllowedDomainsEnvironmentOverridesInstanceSetting(t *testing.T) {
	provider := &fakeOIDCProvider{
		identity: identity.Identity{
			Issuer: "https://idp.example.test", Subject: "may",
			Email: "may@uppies.dev", EmailVerified: true, AuthTime: time.Now().Unix(),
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
	if callback.StatusCode != http.StatusSeeOther || callback.Header.Get("Location") != "/overview" {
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
		if got := safeLocalRedirect(target); got != "/overview" {
			t.Errorf("safeLocalRedirect(%q) = %q, want /overview", target, got)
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
		if got == "/overview" {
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
