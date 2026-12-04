package check

import (
	"bufio"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func listenServiceFixture(t *testing.T, serve func(net.Conn)) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				t.Error(err)
			}
			return
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
			t.Error(err)
			return
		}
		serve(conn)
	}()
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
		<-done
	})
	return listener.Addr().String()
}

func TestRunSMTPChecksTheGreetingAndHello(t *testing.T) {
	cert := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer cert.Close()
	for _, tc := range []struct {
		name   string
		tls    bool
		legacy bool
	}{
		{name: "cleartext"},
		{name: "implicit TLS", tls: true},
		{name: "legacy HELO", legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := listenServiceFixture(t, func(conn net.Conn) {
				if tc.tls {
					conn = tls.Server(conn, &tls.Config{Certificates: cert.TLS.Certificates})
				}
				if _, err := io.WriteString(conn, "220 smtp.example.test ready\r\n"); err != nil {
					t.Error(err)
					return
				}
				reader := bufio.NewReader(conn)
				line, err := reader.ReadString('\n')
				if err != nil || line != "EHLO [127.0.0.1]\r\n" {
					t.Errorf("SMTP initial command = %q, %v", line, err)
					return
				}
				if tc.legacy {
					if _, err := io.WriteString(conn, "502 EHLO unavailable\r\n"); err != nil {
						t.Error(err)
						return
					}
					line, err := reader.ReadString('\n')
					if err != nil || line != "HELO [127.0.0.1]\r\n" {
						t.Errorf("SMTP fallback command = %q, %v", line, err)
						return
					}
				}
				if _, err := io.WriteString(conn, "250-smtp.example.test\r\n250 OK\r\n"); err != nil {
					t.Error(err)
					return
				}
				line, err = reader.ReadString('\n')
				if err != nil || line != "QUIT\r\n" {
					t.Errorf("SMTP ending command = %q, %v", line, err)
				}
			})
			options := HTTPOptions{}
			var wantExpiry time.Time
			if tc.tls {
				addr = "smtps://" + addr
				options.IgnoreTLSErrors = true
				wantExpiry = cert.Certificate().NotAfter
			}
			got := Run(t.Context(), KindSMTP, addr, options, 3*time.Second)
			if !got.OK || !got.CertExpiresAt.Equal(wantExpiry) {
				t.Fatalf("SMTP result: error %q, expiry %v", got.Error, got.CertExpiresAt)
			}
		})
	}
}

func TestRunPostgresChecksTheStartupResponse(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply byte
		want  bool
	}{
		{"TLS supported", 'S', true},
		{"TLS unavailable", 'N', true},
		{"unrelated server", 'H', false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := listenServiceFixture(t, func(conn net.Conn) {
				var request [8]byte
				want := [8]byte{0, 0, 0, 8, 4, 210, 22, 47}
				if _, err := io.ReadFull(conn, request[:]); err != nil || request != want {
					t.Errorf("PostgreSQL SSLRequest = %v, %v", request, err)
					return
				}
				if _, err := conn.Write([]byte{tc.reply}); err != nil {
					t.Error(err)
				}
			})
			got := Run(t.Context(), KindPostgres, addr, HTTPOptions{}, 3*time.Second)
			if got.OK != tc.want {
				t.Fatalf("PostgreSQL result: ok %v, error %q", got.OK, got.Error)
			}
		})
	}
}
