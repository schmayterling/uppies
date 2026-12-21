package check

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"

	"golang.org/x/net/dns/dnsmessage"
)

// typeTLSA is the TLSA resource record type (RFC 6698 section 7.1). dnsmessage has no constant for it.
const typeTLSA dnsmessage.Type = 52

// TLSA certificate usages (RFC 7218 section 2.1).
const (
	usagePKIXTA = 0
	usagePKIXEE = 1
	usageDANETA = 2
	usageDANEEE = 3
)

// tlsaRecord is one TLSA record (RFC 6698 section 2.1).
type tlsaRecord struct {
	usage        uint8
	selector     uint8
	matchingType uint8
	data         []byte
}

// ownedRecord is a TLSA record kept with the lower-cased name it arrived under,
// until the CNAME chains in the same answer say whether that name counts.
type ownedRecord struct {
	owner  string
	record tlsaRecord
}

// errDANEMismatch is the timeline error when no TLSA record accepts the presented certificates.
var errDANEMismatch = errors.New("certificate does not match the tlsa records")

// tlsaNameserver gives the address DANE checks send TLSA queries to. Tests point it at a fake server.
var tlsaNameserver = func() (string, error) {
	return firstNameserver("/etc/resolv.conf")
}

// firstNameserver reads the first nameserver line of a resolv.conf file.
func firstNameserver(path string) (string, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(body)) {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "nameserver" {
			return net.JoinHostPort(fields[1], "53"), nil
		}
	}
	return "", fmt.Errorf("%s names no nameserver", path)
}

// ValidateDANE reports why an HTTP monitor cannot validate its certificate with DANE.
func ValidateDANE(target string, ignoreTLSErrors bool) error {
	parsed, err := url.Parse(target)
	if err != nil || parsed.Scheme != "https" {
		return errors.New("dane needs an https target")
	}
	if ignoreTLSErrors {
		return errors.New("dane and ignore tls errors cannot be on together")
	}
	return nil
}

// daneTLSConfig looks up the target's TLSA records and returns a TLS configuration
// that accepts a server only when its certificates match them (RFC 7671).
func daneTLSConfig(ctx context.Context, target *url.URL) (*tls.Config, error) {
	if target.Scheme != "https" {
		return nil, errors.New("dane needs an https target")
	}
	host := target.Hostname()
	port := target.Port()
	if port == "" {
		port = "443"
	}
	name := "_" + port + "._tcp." + strings.TrimSuffix(host, ".")
	records, err := lookupTLSA(ctx, name)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, fmt.Errorf("no dnssec-validated tlsa records for %s", name)
	}
	return &tls.Config{
		// The VerifyConnection callback below replaces the default verification,
		// so a TLSA match is the only way through.
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			return verifyDANE(records, host, state.PeerCertificates)
		},
	}, nil
}

// verifyDANE accepts the presented chain when any usable TLSA record matches it (RFC 7671 section 5).
func verifyDANE(records []tlsaRecord, host string, presented []*x509.Certificate) error {
	if len(presented) == 0 {
		return errors.New("the server presented no certificate")
	}
	leaf := presented[0]
	intermediates := x509.NewCertPool()
	for _, cert := range presented[1:] {
		intermediates.AddCert(cert)
	}
	var pkixChains [][]*x509.Certificate
	needsPKIX := slices.ContainsFunc(records, func(r tlsaRecord) bool { return r.usage == usagePKIXTA || r.usage == usagePKIXEE })
	if needsPKIX {
		// A failed verification leaves no chains, so the PKIX records below match nothing.
		pkixChains, _ = leaf.Verify(x509.VerifyOptions{DNSName: host, Intermediates: intermediates})
	}
	for _, record := range records {
		switch record.usage {
		case usageDANEEE:
			// Names and expiry are not checked for DANE-EE (RFC 7671 section 5.1).
			if record.matches(leaf) {
				return nil
			}
		case usageDANETA:
			if matchesTrustAnchor(record, leaf, presented, intermediates, host) {
				return nil
			}
		case usagePKIXEE:
			if len(pkixChains) > 0 && record.matches(leaf) {
				return nil
			}
		case usagePKIXTA:
			for _, chain := range pkixChains {
				if slices.ContainsFunc(chain[1:], record.matches) {
					return nil
				}
			}
		}
	}
	return errDANEMismatch
}

// matchesTrustAnchor reports whether a DANE-TA record names a trust anchor that leaf,
// named for host, chains to (RFC 7671 section 5.2).
func matchesTrustAnchor(record tlsaRecord, leaf *x509.Certificate, presented []*x509.Certificate,
	intermediates *x509.CertPool, host string) bool {
	// A "2 0 0" record holds the whole anchor, so the server need not send it (RFC 7671 section 5.2.2).
	if record.selector == 0 && record.matchingType == 0 {
		anchor, err := x509.ParseCertificate(record.data)
		if err == nil && chainsTo(leaf, anchor, intermediates, host) {
			return true
		}
	}
	for _, anchor := range presented {
		if record.matches(anchor) && chainsTo(leaf, anchor, intermediates, host) {
			return true
		}
	}
	return false
}

// chainsTo reports whether leaf, named for host, chains to the DANE-TA trust anchor (RFC 7671 section 5.2).
func chainsTo(leaf, anchor *x509.Certificate, intermediates *x509.CertPool, host string) bool {
	roots := x509.NewCertPool()
	roots.AddCert(anchor)
	_, err := leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: roots, Intermediates: intermediates})
	return err == nil
}

// matches compares the record's data with the selected part of cert (RFC 6698 sections 2.1.2 and 2.1.3).
func (r tlsaRecord) matches(cert *x509.Certificate) bool {
	var selected []byte
	switch r.selector {
	case 0:
		selected = cert.Raw
	case 1:
		selected = cert.RawSubjectPublicKeyInfo
	default:
		return false
	}
	switch r.matchingType {
	case 0:
		return bytes.Equal(selected, r.data)
	case 1:
		sum := sha256.Sum256(selected)
		return bytes.Equal(sum[:], r.data)
	case 2:
		sum := sha512.Sum512(selected)
		return bytes.Equal(sum[:], r.data)
	default:
		return false
	}
}

// lookupTLSA asks the nameserver for name's TLSA records. It returns none unless the
// resolver vouches for the answer with the AD flag, so only DNSSEC-validated records count.
func lookupTLSA(ctx context.Context, name string) ([]tlsaRecord, error) {
	server, err := tlsaNameserver()
	if err != nil {
		return nil, err
	}
	queryName, err := dnsmessage.NewName(name + ".")
	if err != nil {
		return nil, fmt.Errorf("%s is not a valid dns name", name)
	}
	question := dnsmessage.Question{Name: queryName, Type: typeTLSA, Class: dnsmessage.ClassINET}
	query, id, err := tlsaQuery(question)
	if err != nil {
		return nil, err
	}
	answer, err := exchangeDNS(ctx, "udp", server, query, id, question)
	if err != nil {
		return nil, err
	}
	var parser dnsmessage.Parser
	header, err := parser.Start(answer)
	if err != nil {
		return nil, err
	}
	if header.Truncated {
		answer, err = exchangeDNS(ctx, "tcp", server, query, id, question)
		if err != nil {
			return nil, err
		}
		header, err = parser.Start(answer)
		if err != nil {
			return nil, err
		}
	}
	if header.RCode != dnsmessage.RCodeSuccess || !header.AuthenticData {
		return nil, nil
	}
	if err := parser.SkipAllQuestions(); err != nil {
		return nil, err
	}
	var owned []ownedRecord
	aliases := map[string]string{}
	for {
		resource, err := parser.AnswerHeader()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			break
		}
		if err != nil {
			return nil, err
		}
		if resource.Class != dnsmessage.ClassINET {
			if err := parser.SkipAnswer(); err != nil {
				return nil, err
			}
			continue
		}
		switch resource.Type {
		case typeTLSA:
			unknown, err := parser.UnknownResource()
			if err != nil {
				return nil, err
			}
			if len(unknown.Data) < 4 {
				continue
			}
			owned = append(owned, ownedRecord{
				owner: asciiLower(resource.Name.String()),
				record: tlsaRecord{
					usage: unknown.Data[0], selector: unknown.Data[1], matchingType: unknown.Data[2], data: unknown.Data[3:],
				},
			})
		case dnsmessage.TypeCNAME:
			cname, err := parser.CNAMEResource()
			if err != nil {
				return nil, err
			}
			aliases[asciiLower(resource.Name.String())] = asciiLower(cname.CNAME.String())
		default:
			// The answer may also hold signatures that lead to the TLSA records.
			if err := parser.SkipAnswer(); err != nil {
				return nil, err
			}
		}
	}
	// A TLSA record counts only under the queried name or a name it reaches
	// through the CNAMEs in this answer, so follow each alias chain from the
	// queried name before taking any records.
	allowed := map[string]bool{asciiLower(queryName.String()): true}
	for changed := true; changed; {
		changed = false
		for owner, target := range aliases {
			if allowed[owner] && !allowed[target] {
				allowed[target] = true
				changed = true
			}
		}
	}
	var records []tlsaRecord
	for _, record := range owned {
		if allowed[record.owner] {
			records = append(records, record.record)
		}
	}
	return records, nil
}

// tlsaQuery builds a recursive query with the DNSSEC OK and AD bits set, so a validating
// resolver says whether it validated the answer (RFC 6840 section 5.7).
func tlsaQuery(question dnsmessage.Question) (query []byte, id uint16, err error) {
	var random [2]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, 0, err
	}
	id = binary.BigEndian.Uint16(random[:])
	builder := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: id, RecursionDesired: true, AuthenticData: true})
	if err := builder.StartQuestions(); err != nil {
		return nil, 0, err
	}
	if err := builder.Question(question); err != nil {
		return nil, 0, err
	}
	if err := builder.StartAdditionals(); err != nil {
		return nil, 0, err
	}
	var edns dnsmessage.ResourceHeader
	if err := edns.SetEDNS0(1232, dnsmessage.RCodeSuccess, true); err != nil {
		return nil, 0, err
	}
	if err := builder.OPTResource(edns, dnsmessage.OPTResource{}); err != nil {
		return nil, 0, err
	}
	query, err = builder.Finish()
	return query, id, err
}

// exchangeDNS sends one query over UDP or TCP and returns the raw answer to it.
func exchangeDNS(ctx context.Context, network, server string, query []byte, id uint16, question dnsmessage.Question) (
	answer []byte, err error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, network, server)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, conn.Close())
	}()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return nil, err
		}
	}
	answer, err = exchangeOn(conn, network, query, id, question)
	// The socket deadline is the context's, and it can pass before the context's own
	// timer fires, so a socket timeout also means the check ran out of time.
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		return nil, context.DeadlineExceeded
	}
	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return answer, err
}

func exchangeOn(conn net.Conn, network string, query []byte, id uint16, question dnsmessage.Question) ([]byte, error) {
	if network == "udp" {
		if _, err := conn.Write(query); err != nil {
			return nil, err
		}
		// Anyone can send a datagram to this port, so skip packets that do not answer
		// this query and wait for one that does, until the deadline (as package net does).
		buffer := make([]byte, 65_535)
		for {
			n, err := conn.Read(buffer)
			if err != nil {
				return nil, err
			}
			if answersQuery(buffer[:n], id, question) {
				return buffer[:n], nil
			}
		}
	}
	// DNS over TCP prefixes each message with its length (RFC 1035 section 4.2.2).
	framed := binary.BigEndian.AppendUint16(nil, uint16(len(query)))
	if _, err := conn.Write(append(framed, query...)); err != nil {
		return nil, err
	}
	var length [2]byte
	if _, err := io.ReadFull(conn, length[:]); err != nil {
		return nil, err
	}
	answer := make([]byte, binary.BigEndian.Uint16(length[:]))
	if _, err := io.ReadFull(conn, answer); err != nil {
		return nil, err
	}
	if !answersQuery(answer, id, question) {
		return nil, errors.New("the nameserver answered a different query")
	}
	return answer, nil
}

// asciiLower lower-cases only ASCII letters. DNS names fold case for ASCII
// letters only (RFC 4343 section 2), and a name's bytes need not be valid
// UTF-8, so strings.ToLower and strings.EqualFold, which fold by Unicode
// rules, must not be applied to them.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// answersQuery reports whether message is a response to the query with this ID and question.
// DNS names are case-insensitive (RFC 4343), and a resolver may randomize the case
// of the name it echoes back, so the names are compared folding ASCII case only.
func answersQuery(message []byte, id uint16, question dnsmessage.Question) bool {
	var parser dnsmessage.Parser
	header, err := parser.Start(message)
	if err != nil || header.ID != id || !header.Response {
		return false
	}
	answered, err := parser.Question()
	return err == nil && answered.Type == question.Type && answered.Class == question.Class &&
		asciiLower(answered.Name.String()) == asciiLower(question.Name.String())
}
