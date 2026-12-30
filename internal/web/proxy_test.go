package web

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestParseTrustedProxies(t *testing.T) {
	for _, test := range []struct {
		input   string
		wantLen int
		wantErr bool
	}{
		{"", 0, false},
		{"203.0.113.0/24", 1, false},
		{"203.0.113.9", 1, false},
		{"203.0.113.0/24, 198.51.100.7, 2001:db8::/32", 3, false},
		{"not-an-ip", 0, true},
		{"203.0.113.0/33", 0, true},
		{"203.0.113.0/24,,198.51.100.7", 2, false},
	} {
		got, err := parseTrustedProxies(test.input)
		if (err != nil) != test.wantErr || len(got) != test.wantLen {
			t.Errorf("parseTrustedProxies(%q) = %d prefixes, err=%v; want %d, err=%v", test.input, len(got), err, test.wantLen, test.wantErr)
		}
	}
}

func TestClientAddressHonorsForwardedForOnlyFromTrustedProxies(t *testing.T) {
	trusted, err := parseTrustedProxies("203.0.113.0/24")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{trustedProxies: trusted}
	newReq := func(remoteAddr, forwardedFor string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = remoteAddr
		if forwardedFor != "" {
			r.Header.Set("X-Forwarded-For", forwardedFor)
		}
		return r
	}
	cases := []struct {
		name string
		req  *http.Request
		want string
	}{
		{"untrusted ignores spoofed XFF", newReq("198.51.100.9:1234", "1.2.3.4"), "198.51.100.9"},
		{"trusted takes first untrusted from right", newReq("203.0.113.9:443", "198.51.100.7, 203.0.113.10"), "198.51.100.7"},
		{"trusted with no XFF uses RemoteAddr", newReq("203.0.113.9:443", ""), "203.0.113.9"},
		{"trusted with all-trusted XFF uses leftmost", newReq("203.0.113.9:443", "203.0.113.20, 203.0.113.10"), "203.0.113.20"},
		{"untrusted middle hop stops the walk", newReq("203.0.113.9:443", "1.2.3.4, 198.51.100.7, 203.0.113.10"), "198.51.100.7"},
		{"garbage XFF entries are skipped", newReq("203.0.113.9:443", "garbage, 198.51.100.7"), "198.51.100.7"},
	}
	for _, c := range cases {
		if got := s.clientAddress(c.req); got != c.want {
			t.Errorf("%s: clientAddress = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestIsHTTPSHonorsForwardedProtoOnlyFromTrustedProxies(t *testing.T) {
	trusted, err := parseTrustedProxies("203.0.113.0/24")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{trustedProxies: trusted}
	newReq := func(remoteAddr, proto string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = remoteAddr
		if proto != "" {
			r.Header.Set("X-Forwarded-Proto", proto)
		}
		return r
	}
	if s.isHTTPS(newReq("198.51.100.9:1234", "https")) {
		t.Error("untrusted peer: X-Forwarded-Proto https must not count as HTTPS")
	}
	if !s.isHTTPS(newReq("203.0.113.9:443", "https")) {
		t.Error("trusted peer: X-Forwarded-Proto https must count as HTTPS")
	}
	if !s.isHTTPS(newReq("203.0.113.9:443", "https, http")) {
		t.Error("trusted peer: first forwarded proto wins")
	}
	tlsReq := newReq("198.51.100.9:1234", "")
	tlsReq.TLS = &tls.ConnectionState{}
	if !s.isHTTPS(tlsReq) {
		t.Error("direct TLS must count as HTTPS regardless of proxy trust")
	}
}

func TestSessionCookieSecureOnlyBehindTrustedProxy(t *testing.T) {
	login := url.Values{"username": {"may"}, "password": {"correct-horse-battery"}}

	untrusted := newSite(t)
	resp := untrusted.post(t, untrusted.anonymous, "/admin/login", login,
		http.Header{"X-Forwarded-Proto": {"https"}})
	if strings.Contains(resp.Header.Get("Set-Cookie"), "Secure") {
		t.Errorf("untrusted: session cookie must not be Secure from a spoofable header alone: %q", resp.Header.Get("Set-Cookie"))
	}
	if resp.Header.Get("Strict-Transport-Security") != "" {
		t.Errorf("untrusted: no HSTS expected, got %q", resp.Header.Get("Strict-Transport-Security"))
	}

	// httptest.NewServer serves RemoteAddr 127.0.0.1; trust loopback as the proxy.
	trusted := newSiteWithOptions(t, Options{TrustedProxies: "127.0.0.0/8"})
	resp = trusted.post(t, trusted.anonymous, "/admin/login", login,
		http.Header{"X-Forwarded-Proto": {"https"}})
	if !strings.Contains(resp.Header.Get("Set-Cookie"), "Secure") {
		t.Errorf("trusted: session cookie must be Secure behind HTTPS proxy: %q", resp.Header.Get("Set-Cookie"))
	}
	if !strings.Contains(resp.Header.Get("Strict-Transport-Security"), "max-age=") {
		t.Errorf("trusted: HSTS expected over HTTPS, got %q", resp.Header.Get("Strict-Transport-Security"))
	}
}
