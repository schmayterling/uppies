package check

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// fakeTLSAServer answers every TLSA query on one loopback port, over UDP and TCP.
type fakeTLSAServer struct {
	records []tlsaRecord
	// authenticated sets the AD flag, as a validating resolver does for DNSSEC-secure answers.
	authenticated bool
	// truncateUDP answers UDP with the TC flag and no records, so the client must retry over TCP.
	truncateUDP bool
}

func (f fakeTLSAServer) start(t *testing.T) string {
	t.Helper()
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { udp.Close() })
	tcp, err := net.Listen("tcp", udp.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tcp.Close() })
	go func() {
		buffer := make([]byte, 65_535)
		for {
			n, from, err := udp.ReadFrom(buffer)
			if err != nil {
				return
			}
			if _, err := udp.WriteTo(f.answer(t, buffer[:n], f.truncateUDP), from); err != nil {
				return
			}
		}
	}()
	go func() {
		for {
			conn, err := tcp.Accept()
			if err != nil {
				return
			}
			var length [2]byte
			if _, err := io.ReadFull(conn, length[:]); err != nil {
				conn.Close()
				continue
			}
			query := make([]byte, binary.BigEndian.Uint16(length[:]))
			if _, err := io.ReadFull(conn, query); err != nil {
				conn.Close()
				continue
			}
			answer := f.answer(t, query, false)
			conn.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(answer))), answer...))
			conn.Close()
		}
	}()
	return udp.LocalAddr().String()
}

func (f fakeTLSAServer) answer(t *testing.T, query []byte, truncated bool) []byte {
	var parser dnsmessage.Parser
	header, err := parser.Start(query)
	if err != nil {
		t.Error(err)
		return nil
	}
	question, err := parser.Question()
	if err != nil {
		t.Error(err)
		return nil
	}
	builder := dnsmessage.NewBuilder(nil, dnsmessage.Header{
		ID: header.ID, Response: true, RecursionAvailable: true, AuthenticData: f.authenticated, Truncated: truncated,
	})
	if err := builder.StartQuestions(); err != nil {
		t.Error(err)
	}
	if err := builder.Question(question); err != nil {
		t.Error(err)
	}
	if err := builder.StartAnswers(); err != nil {
		t.Error(err)
	}
	if !truncated {
		for _, r := range f.records {
			resource := dnsmessage.ResourceHeader{Name: question.Name, Type: typeTLSA, Class: dnsmessage.ClassINET, TTL: 60}
			data := append([]byte{r.usage, r.selector, r.matchingType}, r.data...)
			if err := builder.UnknownResource(resource, dnsmessage.UnknownResource{Type: typeTLSA, Data: data}); err != nil {
				t.Error(err)
			}
		}
	}
	answer, err := builder.Finish()
	if err != nil {
		t.Error(err)
	}
	return answer
}

// testCertificate signs a certificate for 127.0.0.1, or a CA certificate when parent is nil.
func testCertificate(t *testing.T, parent *x509.Certificate, parentKey *ecdsa.PrivateKey, host string) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "uppies test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	if parent == nil {
		template.IsCA = true
		template.BasicConstraintsValid = true
		template.KeyUsage = x509.KeyUsageCertSign
		parent, parentKey = template, key
	} else {
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		if ip := net.ParseIP(host); ip != nil {
			template.IPAddresses = []net.IP{ip}
		} else {
			template.DNSNames = []string{host}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}

func sha256Of(data []byte) []byte {
	sum := sha256.Sum256(data)
	return sum[:]
}

func sha512Of(data []byte) []byte {
	sum := sha512.Sum512(data)
	return sum[:]
}

func TestRunHTTPWithDANE(t *testing.T) {
	ca, caKey := testCertificate(t, nil, nil, "")
	leaf, leafKey := testCertificate(t, ca, caKey, "127.0.0.1")
	otherLeaf, otherKey := testCertificate(t, ca, caKey, "other.example.test")

	tests := []struct {
		name      string
		path      string
		leaf      *x509.Certificate
		leafKey   *ecdsa.PrivateKey
		dns       fakeTLSAServer
		wantOK    bool
		wantError string
	}{
		{
			name: "a DANE-EE record for the leaf's public key passes",
			leaf: leaf, leafKey: leafKey,
			dns:    fakeTLSAServer{authenticated: true, records: []tlsaRecord{{3, 1, 1, sha256Of(leaf.RawSubjectPublicKeyInfo)}}},
			wantOK: true,
		},
		{
			name: "a record with another hash fails",
			leaf: leaf, leafKey: leafKey,
			dns:       fakeTLSAServer{authenticated: true, records: []tlsaRecord{{3, 1, 1, sha256Of(ca.RawSubjectPublicKeyInfo)}}},
			wantError: "certificate does not match the tlsa records",
		},
		{
			name: "an answer the resolver did not validate fails",
			leaf: leaf, leafKey: leafKey,
			dns:       fakeTLSAServer{records: []tlsaRecord{{3, 1, 1, sha256Of(leaf.RawSubjectPublicKeyInfo)}}},
			wantError: "no dnssec-validated tlsa records for _PORT._tcp.127.0.0.1",
		},
		{
			name: "a DANE-TA record for the test CA passes",
			leaf: leaf, leafKey: leafKey,
			dns:    fakeTLSAServer{authenticated: true, records: []tlsaRecord{{2, 0, 1, sha256Of(ca.Raw)}}},
			wantOK: true,
		},
		{
			name: "a DANE-TA match with a leaf for another name fails",
			leaf: otherLeaf, leafKey: otherKey,
			dns:       fakeTLSAServer{authenticated: true, records: []tlsaRecord{{2, 0, 1, sha256Of(ca.Raw)}}},
			wantError: "certificate does not match the tlsa records",
		},
		{
			name: "an exact DANE-EE record for the whole leaf passes",
			leaf: leaf, leafKey: leafKey,
			dns:    fakeTLSAServer{authenticated: true, records: []tlsaRecord{{3, 0, 0, leaf.Raw}}},
			wantOK: true,
		},
		{
			name: "a SHA-512 DANE-EE record passes",
			leaf: leaf, leafKey: leafKey,
			dns:    fakeTLSAServer{authenticated: true, records: []tlsaRecord{{3, 1, 2, sha512Of(leaf.RawSubjectPublicKeyInfo)}}},
			wantOK: true,
		},
		{
			name: "a redirect to another origin stops the check",
			path: "/elsewhere",
			leaf: leaf, leafKey: leafKey,
			dns:       fakeTLSAServer{authenticated: true, records: []tlsaRecord{{3, 1, 1, sha256Of(leaf.RawSubjectPublicKeyInfo)}}},
			wantError: "stopped at a redirect to another origin, which the tlsa records do not cover",
		},
		{
			name: "a truncated UDP answer is retried over TCP",
			leaf: leaf, leafKey: leafKey,
			dns: fakeTLSAServer{
				authenticated: true, truncateUDP: true,
				records: []tlsaRecord{{3, 1, 1, sha256Of(leaf.RawSubjectPublicKeyInfo)}},
			},
			wantOK: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/elsewhere" {
					http.Redirect(w, r, "https://other.example.test/", http.StatusFound)
				}
			}))
			server.TLS = &tls.Config{Certificates: []tls.Certificate{{
				Certificate: [][]byte{tt.leaf.Raw, ca.Raw}, PrivateKey: tt.leafKey,
			}}}
			server.StartTLS()
			defer server.Close()
			nameserver := tt.dns.start(t)
			original := tlsaNameserver
			tlsaNameserver = func() (string, error) { return nameserver, nil }
			defer func() { tlsaNameserver = original }()

			got := Run(context.Background(), KindHTTP, server.URL+tt.path, HTTPOptions{DANE: true}, 2*time.Second)
			serverURL, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			wantError := strings.ReplaceAll(tt.wantError, "PORT", serverURL.Port())
			if got.OK != tt.wantOK || got.Error != wantError {
				t.Fatalf("got ok=%v error=%q, want ok=%v error=%q", got.OK, got.Error, tt.wantOK, wantError)
			}
			if tt.wantOK && !got.CertExpiresAt.Equal(tt.leaf.NotAfter) {
				t.Fatalf("got certificate expiry %v, want %v", got.CertExpiresAt, tt.leaf.NotAfter)
			}
		})
	}
}
