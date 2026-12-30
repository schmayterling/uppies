// Package identity implements external identity-provider clients.
package identity

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Config contains the settings for one OIDC provider.
type Config struct {
	IssuerURL    string
	ClientID     string
	ClientSecret string
	RedirectURL  string
}

// Identity is the verified identity returned by an OIDC provider.
type Identity struct {
	Issuer        string
	Subject       string
	Email         string
	EmailVerified bool
	// AuthTime is the ID token's auth_time claim (0 when absent).
	// ACR/AMR record the IdP's authentication context/methods when
	// present; vocabularies are IdP-specific, so callers audit them
	// and enforce freshness via AuthTime rather than exact values.
	AuthTime int64
	ACR      string
	AMR      []string
}

// Provider starts an authorization-code flow and validates its response.
type Provider interface {
	AuthorizationURL(ctx context.Context, state, nonce, verifier string, reauthenticate bool) (string, error)
	Authenticate(ctx context.Context, code, verifier, nonce string, reauthenticate bool) (Identity, error)
	Issuer() string
}

type client struct {
	config          Config
	httpClient      *http.Client
	allowedHTTPHost string
	mu              sync.Mutex
	oauth           *oauth2.Config
	verifier        *oidc.IDTokenVerifier
}

// NewProvider validates the settings and creates a lazily discovered OIDC
// client. An unavailable issuer does not prevent local-password sign-in.
func NewProvider(config Config) (Provider, error) {
	if err := validateConfig(config); err != nil {
		return nil, err
	}
	issuer, _ := url.Parse(config.IssuerURL)
	allowedHTTPHost := ""
	if issuer.Scheme == "http" {
		allowedHTTPHost = issuer.Host
	}
	return &client{
		config:          config,
		allowedHTTPHost: allowedHTTPHost,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
			Transport: secureTransport{
				base: http.DefaultTransport, allowedHTTPHost: allowedHTTPHost,
			},
		},
	}, nil
}

func validateConfig(config Config) error {
	if config.IssuerURL == "" || config.ClientID == "" || config.ClientSecret == "" || config.RedirectURL == "" {
		return errors.New("OIDC issuer, client ID, client secret, and redirect URL are all required")
	}
	issuer, err := url.Parse(config.IssuerURL)
	if err != nil || issuer.Host == "" || issuer.User != nil || issuer.Fragment != "" || issuer.RawQuery != "" ||
		!secureURL(issuer) {
		return errors.New("OIDC issuer must be an absolute HTTPS URL without user info, query, or fragment")
	}
	redirect, err := url.Parse(config.RedirectURL)
	if err != nil || redirect.Host == "" || redirect.User != nil || redirect.Fragment != "" ||
		redirect.RawQuery != "" || redirect.Path != "/auth/oidc/callback" || !secureURL(redirect) {
		return errors.New("OIDC redirect URL must be an HTTPS URL ending at /auth/oidc/callback without user info, query, or fragment")
	}
	return nil
}

func secureURL(u *url.URL) bool {
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme != "http" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func (c *client) Issuer() string { return c.config.IssuerURL }

// AuthorizationURL creates an authorization URL with PKCE and an OIDC nonce.
func (c *client) AuthorizationURL(ctx context.Context, state, nonce, verifier string, reauthenticate bool) (string, error) {
	oauth, _, err := c.ensure(ctx)
	if err != nil {
		return "", err
	}
	options := []oauth2.AuthCodeOption{
		oauth2.S256ChallengeOption(verifier),
		oidc.Nonce(nonce),
	}
	if reauthenticate {
		options = append(options,
			oauth2.SetAuthURLParam("prompt", "login"),
			oauth2.SetAuthURLParam("max_age", "0"),
		)
	} else {
		// The callback checks admin auth_time. OIDC providers must include
		// that claim when the request sets max_age.
		options = append(options, oauth2.SetAuthURLParam("max_age", "3600"))
	}
	return oauth.AuthCodeURL(state, options...), nil
}

func (c *client) Authenticate(ctx context.Context, code, verifier, nonce string, reauthenticate bool) (Identity, error) {
	ctx = oidc.ClientContext(ctx, c.httpClient)
	oauth, tokenVerifier, err := c.ensure(ctx)
	if err != nil {
		return Identity{}, err
	}
	token, err := oauth.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return Identity{}, fmt.Errorf("exchange OIDC authorization code: %w", err)
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		return Identity{}, errors.New("OIDC token response did not contain an ID token")
	}
	idToken, err := tokenVerifier.Verify(ctx, rawIDToken)
	if err != nil {
		return Identity{}, fmt.Errorf("verify OIDC ID token: %w", err)
	}
	if idToken.Nonce == "" || subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(nonce)) != 1 {
		return Identity{}, errors.New("OIDC nonce did not match")
	}

	var claims struct {
		Email         string          `json:"email"`
		EmailVerified bool            `json:"email_verified"`
		AuthTime      int64           `json:"auth_time"`
		ACR           string          `json:"acr"`
		AMR           json.RawMessage `json:"amr"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return Identity{}, fmt.Errorf("read OIDC ID token claims: %w", err)
	}
	if reauthenticate {
		now := time.Now().Unix()
		if claims.AuthTime <= 0 || claims.AuthTime > now+30 || now-claims.AuthTime > int64((5*time.Minute).Seconds()) {
			return Identity{}, errors.New("OIDC provider did not confirm a recent authentication")
		}
	}
	return Identity{
		Issuer:        idToken.Issuer,
		Subject:       idToken.Subject,
		Email:         claims.Email,
		EmailVerified: claims.EmailVerified,
		AuthTime:      claims.AuthTime,
		ACR:           claims.ACR,
		AMR:           parseAMR(claims.AMR),
	}, nil
}

func (c *client) ensure(ctx context.Context) (*oauth2.Config, *oidc.IDTokenVerifier, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.oauth == nil {
		ctx = oidc.ClientContext(ctx, c.httpClient)
		provider, err := oidc.NewProvider(ctx, c.config.IssuerURL)
		if err != nil {
			return nil, nil, fmt.Errorf("discover OIDC issuer: %w", err)
		}
		endpoint := provider.Endpoint()
		if !c.endpointAllowed(endpoint.AuthURL) || !c.endpointAllowed(endpoint.TokenURL) {
			return nil, nil, errors.New("OIDC authorization and token endpoints must use HTTPS")
		}
		c.oauth = &oauth2.Config{
			ClientID:     c.config.ClientID,
			ClientSecret: c.config.ClientSecret,
			Endpoint:     endpoint,
			RedirectURL:  c.config.RedirectURL,
			// Only the claims actually read (email, email_verified,
			// auth_time): requesting profile would widen IdP consent
			// for data this client never uses (AUTH-12).
			Scopes: []string{oidc.ScopeOpenID, "email"},
		}
		// Pin accepted signing algorithms explicitly to the
		// asymmetric set the provider advertises, instead of relying
		// on library defaults (AUTH-12). Symmetric/none algorithms
		// are never admitted; RS256 remains the fail-closed fallback.
		var discovery struct {
			Algorithms []string `json:"id_token_signing_alg_values_supported"`
		}
		if err := provider.Claims(&discovery); err != nil {
			return nil, nil, fmt.Errorf("read OIDC discovery claims: %w", err)
		}
		allowed := []string{oidc.RS256, oidc.RS384, oidc.RS512, oidc.ES256, oidc.ES384,
			oidc.ES512, oidc.PS256, oidc.PS384, oidc.PS512, oidc.EdDSA}
		var pinned []string
		for _, alg := range discovery.Algorithms {
			if slices.Contains(allowed, alg) {
				pinned = append(pinned, alg)
			}
		}
		if len(pinned) == 0 {
			pinned = []string{oidc.RS256}
		}
		c.verifier = provider.Verifier(&oidc.Config{
			ClientID:             c.config.ClientID,
			SupportedSigningAlgs: pinned,
		})
	}
	return c.oauth, c.verifier, nil
}

func (c *client) endpointAllowed(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	return u.Scheme == "http" && c.allowedHTTPHost != "" &&
		strings.EqualFold(u.Host, c.allowedHTTPHost)
}

type secureTransport struct {
	base            http.RoundTripper
	allowedHTTPHost string
}

func (t secureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Scheme != "https" &&
		(request.URL.Scheme != "http" || t.allowedHTTPHost == "" ||
			!strings.EqualFold(request.URL.Host, t.allowedHTTPHost)) {
		return nil, errors.New("OIDC endpoints must use HTTPS")
	}
	return t.base.RoundTrip(request)
}

// parseAMR accepts both the spec array form and the single-string form
// some providers emit; anything else yields no methods.
func parseAMR(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return list
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil && single != "" {
		return []string{single}
	}
	return nil
}
