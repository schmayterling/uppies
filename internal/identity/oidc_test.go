package identity

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestOIDCProviderDiscoversExchangesAndValidatesIdentity(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var (
		tokenNonce    = "expected-nonce"
		tokenAudience = "client-id"
		codeVerifier  string
		authTime      = time.Now().Unix()
	)
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": server.URL, "authorization_endpoint": server.URL + "/authorize",
			"token_endpoint": server.URL + "/token", "jwks_uri": server.URL + "/jwks",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kty": "RSA", "use": "sig", "kid": "test-key", "alg": "RS256",
				"n": base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString([]byte{1, 0, 1}),
			}},
		})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != "auth-code" {
			http.Error(w, "bad code exchange", http.StatusBadRequest)
			return
		}
		codeVerifier = r.Form.Get("code_verifier")
		idToken, err := signIDToken(key, map[string]any{
			"iss": server.URL, "sub": "subject-123", "aud": tokenAudience,
			"exp": time.Now().Add(5 * time.Minute).Unix(),
			"iat": time.Now().Unix(), "auth_time": authTime, "nonce": tokenNonce,
			"email": "user@example.test", "email_verified": true,
			"acr": "urn:test:gold", "amr": []string{"pwd", "mfa"},
		})
		if err != nil {
			http.Error(w, "could not sign token", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "access-token-not-used", "token_type": "Bearer",
			"expires_in": 300, "id_token": idToken,
		})
	})

	client, err := NewProvider(Config{
		IssuerURL: server.URL, ClientID: "client-id", ClientSecret: "client-secret",
		RedirectURL: "https://uppies.example.test/auth/oidc/callback",
	})
	if err != nil {
		t.Fatal(err)
	}
	const (
		state    = "random-state"
		nonce    = "expected-nonce"
		verifier = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-._~"
	)
	rawAuthURL, err := client.AuthorizationURL(t.Context(), state, nonce, verifier, true)
	if err != nil {
		t.Fatal(err)
	}
	authURL, err := url.Parse(rawAuthURL)
	if err != nil {
		t.Fatal(err)
	}
	challenge := sha256.Sum256([]byte(verifier))
	if authURL.Query().Get("state") != state ||
		authURL.Query().Get("nonce") != nonce ||
		authURL.Query().Get("code_challenge") != base64.RawURLEncoding.EncodeToString(challenge[:]) ||
		authURL.Query().Get("code_challenge_method") != "S256" ||
		authURL.Query().Get("prompt") != "login" || authURL.Query().Get("max_age") != "0" {
		t.Fatalf("authorization URL did not require fresh authentication with state, nonce, and PKCE: %s", authURL)
	}

	got, err := client.Authenticate(t.Context(), "auth-code", verifier, nonce, true)
	if err != nil {
		t.Fatal(err)
	}
	if got.Issuer != server.URL || got.Subject != "subject-123" ||
		got.Email != "user@example.test" || !got.EmailVerified {
		t.Fatalf("verified identity: %+v", got)
	}
	if got.ACR != "urn:test:gold" || len(got.AMR) != 2 || got.AMR[0] != "pwd" || got.AMR[1] != "mfa" || got.AuthTime != authTime {
		t.Fatalf("assurance claims: %+v", got)
	}
	if codeVerifier != verifier {
		t.Fatalf("token endpoint code_verifier = %q, want %q", codeVerifier, verifier)
	}

	tokenNonce = "wrong-nonce"
	if _, err := client.Authenticate(t.Context(), "auth-code", verifier, nonce, true); err == nil {
		t.Fatal("ID token with a mismatched nonce was accepted")
	}
	tokenNonce = nonce
	tokenAudience = "another-client"
	if _, err := client.Authenticate(t.Context(), "auth-code", verifier, nonce, true); err == nil {
		t.Fatal("ID token with a mismatched audience was accepted")
	}
	tokenAudience = "client-id"
	authTime = time.Now().Add(-6 * time.Minute).Unix()
	if _, err := client.Authenticate(t.Context(), "auth-code", verifier, nonce, true); err == nil {
		t.Fatal("linking accepted an ID token without recent authentication")
	}
}

func TestOIDCConfigRequiresSecureProductionURLs(t *testing.T) {
	base := Config{
		IssuerURL: "https://issuer.example.test", ClientID: "client",
		ClientSecret: "secret", RedirectURL: "https://uppies.example.test/auth/oidc/callback",
	}
	if err := validateConfig(base); err != nil {
		t.Fatalf("valid OIDC config: %v", err)
	}
	base.IssuerURL = "http://issuer.example.test"
	if err := validateConfig(base); err == nil {
		t.Fatal("plain HTTP non-local issuer was accepted")
	}
	base.IssuerURL = "https://issuer.example.test"
	base.RedirectURL = "http://uppies.example.test/auth/oidc/callback"
	if err := validateConfig(base); err == nil {
		t.Fatal("plain HTTP non-local callback was accepted")
	}
	base.RedirectURL = "http://localhost:8080/auth/oidc/callback"
	if err := validateConfig(base); err != nil {
		t.Fatalf("localhost callback for development: %v", err)
	}
}

func TestOIDCEndpointsMustUseTLSOutsideLocalDevelopment(t *testing.T) {
	provider, err := NewProvider(Config{
		IssuerURL: "https://issuer.example.test", ClientID: "client",
		ClientSecret: "secret", RedirectURL: "https://uppies.example.test/auth/oidc/callback",
	})
	if err != nil {
		t.Fatal(err)
	}
	production := provider.(*client)
	if !production.endpointAllowed("https://issuer.example.test/token") ||
		production.endpointAllowed("http://issuer.example.test/token") ||
		production.endpointAllowed("http://127.0.0.1/token") {
		t.Fatal("production OIDC client accepted an insecure endpoint")
	}

	localProvider, err := NewProvider(Config{
		IssuerURL: "http://127.0.0.1:8081", ClientID: "client",
		ClientSecret: "secret", RedirectURL: "http://localhost:8080/auth/oidc/callback",
	})
	if err != nil {
		t.Fatal(err)
	}
	local := localProvider.(*client)
	if !local.endpointAllowed("http://127.0.0.1:8081/token") ||
		local.endpointAllowed("http://127.0.0.1:8082/token") {
		t.Fatal("local OIDC exception was broader than the configured issuer host")
	}
}

func signIDToken(key *rsa.PrivateKey, claims map[string]any) (string, error) {
	header, err := json.Marshal(map[string]string{"alg": "RS256", "kid": "test-key", "typ": "JWT"})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	unsigned := base64.RawURLEncoding.EncodeToString(header) + "." +
		base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

func TestOIDCConfigRejectsMalformedIssuer(t *testing.T) {
	for _, issuer := range []string{
		"", "//issuer.example.test", "https://user:pass@issuer.example.test",
		"https://issuer.example.test?tenant=other", "https://issuer.example.test#fragment",
	} {
		t.Run(fmt.Sprintf("%q", issuer), func(t *testing.T) {
			config := Config{
				IssuerURL: issuer, ClientID: "client", ClientSecret: "secret",
				RedirectURL: "https://uppies.example.test/auth/oidc/callback",
			}
			if err := validateConfig(config); err == nil {
				t.Fatalf("malformed issuer %q was accepted", issuer)
			}
		})
	}
}

func TestUnavailableIssuerDoesNotBlockLocalStartup(t *testing.T) {
	provider, err := NewProvider(Config{
		IssuerURL: "http://127.0.0.1:1", ClientID: "client", ClientSecret: "secret",
		RedirectURL: "https://uppies.example.test/auth/oidc/callback",
	})
	if err != nil {
		t.Fatalf("provider configuration should not require issuer availability: %v", err)
	}
	if _, err := provider.AuthorizationURL(t.Context(), "state", "nonce", strings.Repeat("v", 43), false); err == nil {
		t.Fatal("unavailable issuer produced an authorization URL")
	}
}
