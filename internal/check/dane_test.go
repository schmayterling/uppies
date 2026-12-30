package check

import (
	"cmp"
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
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
	// rcode is the response code, success when zero.
	rcode dnsmessage.RCode
	// strayFirst sends the strayAnswers over UDP before the real answer.
	strayFirst bool
	// onlyStray sends the strayAnswers over UDP and never the real answer.
	onlyStray bool
	// strayTCP answers TCP with the first stray answer instead of the real one.
	strayTCP bool
	// upperCaseName changes only the case of the question name in answers, as a
	// resolver doing 0x20 randomization would.
	upperCaseName bool
	// aliases are CNAME records (owner, target) sent with every answer. An empty
	// owner is the question's name.
	aliases [][2]string
	// otherOwner puts the TLSA records under this name instead of the question's.
	otherOwner string
}

// strayAnswers each spoil one part of an answer, so it no longer answers the query that was sent.
var strayAnswers = []func(*dnsmessage.Header, *dnsmessage.Question){
	func(h *dnsmessage.Header, q *dnsmessage.Question) { h.ID++ },
	func(h *dnsmessage.Header, q *dnsmessage.Question) { h.Response = false },
	func(h *dnsmessage.Header, q *dnsmessage.Question) {
		q.Name = dnsmessage.MustNewName("_443._tcp.other.example.test.")
	},
}

// TCP and UDP allocate ports independently. Keep the TCP reservation until
// UDP binds to the same port, so neither server starts with a partial pair.
func listenTLSAPair(t *testing.T) (net.Listener, net.PacketConn) {
	t.Helper()
	const maxCandidates = 10
	for candidate := 1; ; candidate++ {
		tcp, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		udp, err := net.ListenPacket("udp", tcp.Addr().String())
		if err == nil {
			t.Cleanup(func() { tcp.Close() })
			t.Cleanup(func() { udp.Close() })
			return tcp, udp
		}
		if closeErr := tcp.Close(); closeErr != nil {
			t.Fatal(errors.Join(err, closeErr))
		}
		if !errors.Is(err, syscall.EADDRINUSE) || candidate == maxCandidates {
			t.Fatal(err)
		}
	}
}

func (f fakeTLSAServer) start(t *testing.T) string {
	t.Helper()
	tcp, udp := listenTLSAPair(t)
	go func() {
		buffer := make([]byte, 65_535)
		for {
			n, from, err := udp.ReadFrom(buffer)
			if err != nil {
				return
			}
			if f.strayFirst || f.onlyStray {
				for _, spoil := range strayAnswers {
					if _, err := udp.WriteTo(f.answer(t, buffer[:n], f.truncateUDP, spoil), from); err != nil {
						return
					}
				}
			}
			if f.onlyStray {
				continue
			}
			if _, err := udp.WriteTo(f.answer(t, buffer[:n], f.truncateUDP, nil), from); err != nil {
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
			var spoil func(*dnsmessage.Header, *dnsmessage.Question)
			if f.strayTCP {
				spoil = strayAnswers[0]
			}
			answer := f.answer(t, query, false, spoil)
			conn.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(answer))), answer...))
			conn.Close()
		}
	}()
	return udp.LocalAddr().String()
}

// answer builds the reply to query. A non-nil spoil changes its header or question first.
func (f fakeTLSAServer) answer(t *testing.T, query []byte, truncated bool, spoil func(*dnsmessage.Header, *dnsmessage.Question)) []byte {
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
	reply := dnsmessage.Header{
		ID: header.ID, Response: true, RecursionAvailable: true, AuthenticData: f.authenticated, Truncated: truncated, RCode: f.rcode,
	}
	if spoil != nil {
		spoil(&reply, &question)
	}
	if f.upperCaseName {
		question.Name = dnsmessage.MustNewName(strings.ToUpper(question.Name.String()))
	}
	builder := dnsmessage.NewBuilder(nil, reply)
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
		for _, alias := range f.aliases {
			owner := question.Name
			if alias[0] != "" {
				owner = dnsmessage.MustNewName(alias[0])
			}
			header := dnsmessage.ResourceHeader{Name: owner, Type: dnsmessage.TypeCNAME, Class: dnsmessage.ClassINET, TTL: 60}
			if err := builder.CNAMEResource(header, dnsmessage.CNAMEResource{CNAME: dnsmessage.MustNewName(alias[1])}); err != nil {
				t.Error(err)
			}
		}
		for _, r := range f.records {
			owner := question.Name
			if f.otherOwner != "" {
				owner = dnsmessage.MustNewName(f.otherOwner)
			}
			resource := dnsmessage.ResourceHeader{Name: owner, Type: typeTLSA, Class: dnsmessage.ClassINET, TTL: 60}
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
		name    string
		path    string
		leaf    *x509.Certificate
		leafKey *ecdsa.PrivateKey
		// leafOnly makes the server send its leaf without the CA certificate.
		leafOnly  bool
		dns       fakeTLSAServer
		timeout   time.Duration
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
			name: "a DANE-TA record with the whole CA certificate passes when the server sends only its leaf",
			leaf: leaf, leafKey: leafKey, leafOnly: true,
			dns:    fakeTLSAServer{authenticated: true, records: []tlsaRecord{{2, 0, 0, ca.Raw}}},
			wantOK: true,
		},
		{
			// The test CA is not in the system roots, so CA validation fails.
			name: "a PKIX-EE record for a leaf no trusted CA signed fails",
			leaf: leaf, leafKey: leafKey,
			dns:       fakeTLSAServer{authenticated: true, records: []tlsaRecord{{1, 1, 1, sha256Of(leaf.RawSubjectPublicKeyInfo)}}},
			wantError: "certificate does not match the tlsa records",
		},
		{
			name: "a PKIX-TA record for a CA outside the system roots fails",
			leaf: leaf, leafKey: leafKey,
			dns:       fakeTLSAServer{authenticated: true, records: []tlsaRecord{{0, 0, 1, sha256Of(ca.Raw)}}},
			wantError: "certificate does not match the tlsa records",
		},
		{
			name: "a SERVFAIL answer fails even with the AD flag",
			leaf: leaf, leafKey: leafKey,
			dns: fakeTLSAServer{
				authenticated: true, rcode: dnsmessage.RCodeServerFailure,
				records: []tlsaRecord{{3, 1, 1, sha256Of(leaf.RawSubjectPublicKeyInfo)}},
			},
			wantError: "no dnssec-validated tlsa records for _PORT._tcp.127.0.0.1",
		},
		{
			name: "stray UDP answers before the real one are skipped",
			leaf: leaf, leafKey: leafKey,
			dns: fakeTLSAServer{
				authenticated: true, strayFirst: true,
				records: []tlsaRecord{{3, 1, 1, sha256Of(leaf.RawSubjectPublicKeyInfo)}},
			},
			wantOK: true,
		},
		{
			name: "only stray UDP answers time out",
			leaf: leaf, leafKey: leafKey,
			dns: fakeTLSAServer{
				authenticated: true, onlyStray: true,
				records: []tlsaRecord{{3, 1, 1, sha256Of(leaf.RawSubjectPublicKeyInfo)}},
			},
			timeout:   300 * time.Millisecond,
			wantError: "no answer within 300ms",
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
		{
			name: "an answer whose question name differs only in case passes",
			leaf: leaf, leafKey: leafKey,
			dns: fakeTLSAServer{
				authenticated: true, upperCaseName: true,
				records: []tlsaRecord{{3, 1, 1, sha256Of(leaf.RawSubjectPublicKeyInfo)}},
			},
			wantOK: true,
		},
		{
			name: "an answer to a different query over TCP fails",
			leaf: leaf, leafKey: leafKey,
			dns: fakeTLSAServer{
				authenticated: true, truncateUDP: true, strayTCP: true,
				records: []tlsaRecord{{3, 1, 1, sha256Of(leaf.RawSubjectPublicKeyInfo)}},
			},
			wantError: "the nameserver answered a different query",
		},
		{
			name: "a TLSA record under an unrelated name is not trusted",
			leaf: leaf, leafKey: leafKey,
			dns: fakeTLSAServer{
				authenticated: true, otherOwner: "_443._tcp.other.example.test.",
				records: []tlsaRecord{{3, 1, 1, sha256Of(leaf.RawSubjectPublicKeyInfo)}},
			},
			wantError: "no dnssec-validated tlsa records for _PORT._tcp.127.0.0.1",
		},
		{
			name: "a TLSA record under a CNAME target passes",
			leaf: leaf, leafKey: leafKey,
			dns: fakeTLSAServer{
				authenticated: true, otherOwner: "other.example.test.",
				aliases: [][2]string{{"", "other.example.test."}},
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
			chain := [][]byte{tt.leaf.Raw, ca.Raw}
			if tt.leafOnly {
				chain = chain[:1]
			}
			server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: chain, PrivateKey: tt.leafKey}}}
			server.StartTLS()
			defer server.Close()
			nameserver := tt.dns.start(t)
			original := tlsaNameserver
			tlsaNameserver = func() (string, error) { return nameserver, nil }
			defer func() { tlsaNameserver = original }()

			got := Run(context.Background(), KindHTTP, server.URL+tt.path, HTTPOptions{DANE: true}, cmp.Or(tt.timeout, 2*time.Second))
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

// TestAnswersQueryNameCaseFoldingIsASCII pins RFC 4343 section 2: only ASCII
// letters fold, so a name that differs from the query under Unicode case
// folding alone (long s, Kelvin sign) does not answer it.
func TestAnswersQueryNameCaseFoldingIsASCII(t *testing.T) {
	tests := []struct {
		name     string
		query    string
		answered string
		want     bool
	}{
		{name: "the same name", query: "s.example.", answered: "s.example.", want: true},
		{name: "ASCII case differs", query: "s.example.", answered: "S.EXAMPLE.", want: true},
		{name: "long s is not s", query: "s.example.", answered: "\u017f.example.", want: false},
		{name: "Kelvin sign is not k", query: "k.example.", answered: "\u212a.example.", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			builder := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 42, Response: true})
			if err := builder.StartQuestions(); err != nil {
				t.Fatal(err)
			}
			answered := dnsmessage.Question{Name: dnsmessage.MustNewName(tt.answered), Type: typeTLSA, Class: dnsmessage.ClassINET}
			if err := builder.Question(answered); err != nil {
				t.Fatal(err)
			}
			message, err := builder.Finish()
			if err != nil {
				t.Fatal(err)
			}
			question := dnsmessage.Question{Name: dnsmessage.MustNewName(tt.query), Type: typeTLSA, Class: dnsmessage.ClassINET}
			if got := answersQuery(message, 42, question); got != tt.want {
				t.Fatalf("answersQuery(%q against %q) = %v, want %v", tt.answered, tt.query, got, tt.want)
			}
		})
	}
}

func TestFirstNameserver(t *testing.T) {
	tests := []struct {
		name      string
		resolv    string
		want      string
		wantError bool
	}{
		{name: "no nameserver line", resolv: "search example.test\noptions edns0\n", wantError: true},
		{name: "a comment before the nameserver", resolv: "# nameserver 192.0.2.1\nnameserver 192.0.2.53\n", want: "192.0.2.53:53"},
		{name: "an IPv6 nameserver", resolv: "nameserver 2001:db8::53\nnameserver 192.0.2.53\n", want: "[2001:db8::53]:53"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "resolv.conf")
			if err := os.WriteFile(path, []byte(tt.resolv), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := firstNameserver(path)
			if got != tt.want || (err != nil) != tt.wantError {
				t.Fatalf("got %q, error %v, want %q, error %v", got, err, tt.want, tt.wantError)
			}
		})
	}
	t.Run("a missing file", func(t *testing.T) {
		_, err := firstNameserver(filepath.Join(t.TempDir(), "resolv.conf"))
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("got error %v, want a missing-file error", err)
		}
	})
}

// deadlineOnlyContext has a deadline but never reports it as passed, like a context whose
// timer has not fired yet on a loaded machine when the socket deadline already has.
type deadlineOnlyContext struct {
	context.Context
	deadline time.Time
}

func (c deadlineOnlyContext) Deadline() (time.Time, bool) { return c.deadline, true }

func TestADNSTimeoutIsReportedAsNoAnswerBeforeTheContextNotices(t *testing.T) {
	silent, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := silent.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx := deadlineOnlyContext{Context: context.Background(), deadline: time.Now().Add(50 * time.Millisecond)}
	question := dnsmessage.Question{Name: dnsmessage.MustNewName("_443._tcp.example.test."), Type: 52, Class: dnsmessage.ClassINET}
	_, err = exchangeDNS(ctx, "udp", silent.LocalAddr().String(), []byte{0, 1}, 1, question)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want context.DeadlineExceeded so the timeline says no answer within the timeout", err)
	}
}
