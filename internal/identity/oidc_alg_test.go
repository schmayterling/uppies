package identity

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// algTestServer serves OIDC discovery advertising advertisedAlgs (nil omits
// the field) and a token endpoint issuing ID tokens signed with tokenAlg.
func algTestServer(t *testing.T, advertisedAlgs []string, tokenAlg string) (*httptest.Server, *rsa.PrivateKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var server *httptest.Server
	mux := http.NewServeMux()
	server = httptest.NewServer(mux)
	t.Cleanup(server.Close)
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		doc := map[string]any{
			"issuer":                                server.URL,
			"authorization_endpoint":                server.URL + "/authorize",
			"token_endpoint":                        server.URL + "/token",
			"jwks_uri":                              server.URL + "/jwks",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": advertisedAlgs,
		}
		if advertisedAlgs == nil {
			delete(doc, "id_token_signing_alg_values_supported")
		}
		_ = json.NewEncoder(w).Encode(doc)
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
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims := map[string]any{
			"iss": server.URL, "sub": "subject-123", "aud": "client-id",
			"exp": time.Now().Add(5 * time.Minute).Unix(), "iat": time.Now().Unix(),
			"auth_time": time.Now().Unix(), "nonce": "n",
			"email": "user@example.test", "email_verified": true,
		}
		token, err := signTokenAlg(key, tokenAlg, claims)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "unused", "token_type": "Bearer",
			"expires_in": 300, "id_token": token,
		})
	})
	return server, key
}

func signTokenAlg(key *rsa.PrivateKey, alg string, claims map[string]any) (string, error) {
	header, err := json.Marshal(map[string]string{"alg": alg, "kid": "test-key", "typ": "JWT"})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	unsigned := base64.RawURLEncoding.EncodeToString(header) + "." +
		base64.RawURLEncoding.EncodeToString(payload)
	switch alg {
	case "RS256":
		digest := sha256.Sum256([]byte(unsigned))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		if err != nil {
			return "", err
		}
		return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig), nil
	case "HS256":
		mac := hmac.New(sha256.New, []byte("client-secret"))
		mac.Write([]byte(unsigned))
		return unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
	case "none":
		return unsigned + ".", nil
	default:
		return "", fmt.Errorf("unsupported test alg %q", alg)
	}
}

func TestOIDCVerifiesOnlyPinnedSigningAlgorithms(t *testing.T) {
	cases := []struct {
		name       string
		advertised []string
		tokenAlg   string
		wantErr    bool
	}{
		{"RS256 advertised and used", []string{"RS256"}, "RS256", false},
		{"HS256 and none advertised are never acceptable", []string{"RS256", "HS256", "none"}, "HS256", true},
		{"none token rejected", []string{"RS256", "none"}, "none", true},
		{"ES256-only discovery rejects RS256 token", []string{"ES256"}, "RS256", true},
		{"omitted discovery field falls back to RS256", nil, "RS256", false},
		{"omitted discovery field rejects HS256 token", nil, "HS256", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, _ := algTestServer(t, tc.advertised, tc.tokenAlg)
			client, err := NewProvider(Config{
				IssuerURL: server.URL, ClientID: "client-id", ClientSecret: "client-secret",
				RedirectURL: "https://uppies.example.test/auth/oidc/callback",
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Authenticate(t.Context(), "code", "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-._~", "n", false)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Authenticate = %v, wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

func TestOIDCAuthorizationURLRequestsOnlyNeededScopes(t *testing.T) {
	server, _ := algTestServer(t, []string{"RS256"}, "RS256")
	client, err := NewProvider(Config{
		IssuerURL: server.URL, ClientID: "client-id", ClientSecret: "client-secret",
		RedirectURL: "https://uppies.example.test/auth/oidc/callback",
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := client.AuthorizationURL(t.Context(), "state", "nonce", "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-._~", false)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Query().Get("scope"); got != "openid email" {
		t.Fatalf("scope = %q, want %q (profile claims are never read)", got, "openid email")
	}
	if got := u.Query().Get("max_age"); got != "3600" {
		t.Fatalf("sign-in max_age = %q, want one hour for admin auth_time", got)
	}
	if u.Query().Has("prompt") {
		t.Fatal("ordinary sign-in forced an immediate reauthentication")
	}
}
