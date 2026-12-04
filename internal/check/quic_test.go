package check

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"golang.org/x/net/quic"
)

func TestRunQUICHandshakesWithTheConfiguredALPN(t *testing.T) {
	certificate := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer certificate.Close()
	endpoint, err := quic.Listen("udp4", "127.0.0.1:0", &quic.Config{
		TLSConfig: &tls.Config{Certificates: certificate.TLS.Certificates, NextProtos: []string{"h3", "uppies-test"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeQUICFixture(t, endpoint) })
	addr := endpoint.LocalAddr().String()
	untrusted := Run(t.Context(), KindQUIC, addr, HTTPOptions{}, 3*time.Second)
	if untrusted.OK {
		t.Fatal("a strict QUIC check accepted a self-signed certificate")
	}

	options := HTTPOptions{IgnoreTLSErrors: true}
	custom := "quic://" + addr + "?alpn=uppies-test"
	for _, target := range []string{addr, custom} {
		result := Run(t.Context(), KindQUIC, target, options, 3*time.Second)
		if !result.OK || !result.CertExpiresAt.Equal(certificate.Certificate().NotAfter) {
			t.Fatalf("QUIC check for %q: error %q, certificate expiry %v", target, result.Error, result.CertExpiresAt)
		}
	}
	badALPN := Run(t.Context(), KindQUIC, "quic://"+addr+"?alpn=other", options, 3*time.Second)
	if badALPN.OK {
		t.Fatal("a QUIC check passed with an unsupported ALPN")
	}
}

func TestQUICFallbackStartsBeforeThePreferredFamilyTimesOut(t *testing.T) {
	blackhole, err := net.ListenPacket("udp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback is unavailable: %v", err)
	}
	defer blackhole.Close()
	port := strconv.Itoa(blackhole.LocalAddr().(*net.UDPAddr).Port)

	certificate := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer certificate.Close()
	server, err := quic.Listen("udp4", net.JoinHostPort("127.0.0.1", port), &quic.Config{
		TLSConfig: &tls.Config{Certificates: certificate.TLS.Certificates, NextProtos: []string{"h3"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeQUICFixture(t, server) })
	client, err := quic.Listen("udp", ":0", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeQUICFixture(t, client) })

	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	addrs := []netip.Addr{netip.IPv6Loopback(), netip.AddrFrom4([4]byte{127, 0, 0, 1})}
	config := &quic.Config{TLSConfig: &tls.Config{NextProtos: []string{"h3"}, InsecureSkipVerify: true}}
	start := time.Now()
	if _, err := dialQUIC(ctx, client, addrs, port, config); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("IPv4 fallback took %s, want under 2s while IPv6 is silent", elapsed)
	}
}

func closeQUICFixture(t *testing.T, endpoint *quic.Endpoint) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_ = endpoint.Close(ctx)
}
