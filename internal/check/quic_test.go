package check

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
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
	defer func() {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_ = endpoint.Close(ctx)
	}()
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
