// Package check runs one availability check against a target.
package check

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sync/atomic"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
)

// Monitor kinds.
const (
	KindHTTP      = "http"
	KindQUIC      = "quic"
	KindTCP       = "tcp"
	KindSMTP      = "smtp"
	KindPostgres  = "postgres"
	KindDNS       = "dns"
	KindPing      = "ping"
	KindContainer = "container"
	// KindPush monitors are not checked from here: the monitored job reports in.
	KindPush = "push"
	// KindGroup monitors are not checked from here: the engine combines their members' states.
	KindGroup = "group"
)

// Kinds lists the monitor kinds in the order forms show them.
var Kinds = []string{KindHTTP, KindQUIC, KindTCP, KindSMTP, KindPostgres, KindDNS, KindPing, KindContainer, KindPush, KindGroup}

// CanIgnoreTLSErrors reports which checks use the monitor's TLS setting.
func CanIgnoreTLSErrors(kind string) bool {
	return kind == KindHTTP || kind == KindQUIC || kind == KindSMTP
}

// maxKeywordBody caps how much of a response is read when looking for a keyword.
const maxKeywordBody = 1 << 20

// Result is the outcome of one check.
type Result struct {
	OK      bool
	Latency time.Duration
	// Error says why the check failed, in words fit for the timeline. Empty when OK.
	Error string
	// CertExpiresAt is when the server's certificate expires. Zero unless a TLS check connected.
	CertExpiresAt time.Time
}

// The per-check deadline comes from the context, so the clients themselves have none.
var httpClient = &http.Client{}

// insecureHTTPClient accepts any certificate, for monitors that ignore TLS errors.
var insecureHTTPClient = newInsecureHTTPClient()

func newInsecureHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	return &http.Client{Transport: transport}
}

// HTTPMethods lists the request methods an HTTP monitor can send, in the order forms show them.
var HTTPMethods = []string{http.MethodGet, http.MethodHead}

// HTTPOptions are the HTTP settings. QUIC and SMTP over TLS also use IgnoreTLSErrors.
type HTTPOptions struct {
	// Method is the request method, GET when empty. A HEAD answer has no body, so it cannot match a keyword.
	Method string
	// Keyword is text the response body must contain, empty for none.
	Keyword string
	// IgnoreTLSErrors accepts certificates that are self-signed, expired or for another name.
	IgnoreTLSErrors bool
	// AcceptedStatusCodes replaces the default 200-299 range when set.
	AcceptedStatusCodes string
	// Headers is a JSON object of headers to send to the configured origin.
	Headers string
	// SOCKSProxy overrides the process proxy for this monitor alone.
	SOCKSProxy string
	// DANE accepts an https server only when its certificates match its DNSSEC-validated TLSA records.
	DANE bool
}

// ValidateTarget reports whether target is well formed for the monitor kind.
func ValidateTarget(kind, target string) error {
	switch kind {
	case KindHTTP:
		u, err := url.Parse(target)
		if err != nil {
			return fmt.Errorf("not a valid url: %w", err)
		}
		if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("the url must start with http:// or https:// and name a host")
		}
		return nil
	case KindQUIC:
		_, _, _, err := parseQUICTarget(target)
		return err
	case KindSMTP:
		_, _, _, err := parseSMTPTarget(target)
		return err
	case KindPostgres:
		_, _, err := numericHostPort(target)
		return err
	case KindTCP:
		host, port, err := net.SplitHostPort(target)
		if err != nil || host == "" || port == "" {
			return errors.New("the target must be host:port, for example db.example.com:5432")
		}
		return nil
	case KindContainer:
		_, _, err := containerTarget(target)
		return err
	case KindDNS, KindPing:
		if !hostnamePattern.MatchString(target) {
			return errors.New("the target must be a hostname or address without a scheme or port, for example example.com")
		}
		return nil
	case KindPush, KindGroup:
		return nil
	default:
		return fmt.Errorf("unknown monitor kind %q", kind)
	}
}

var hostnamePattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.:-]*[A-Za-z0-9])?$`)

// Run performs one check and gives up after timeout.
func Run(ctx context.Context, kind, target string, options HTTPOptions, timeout time.Duration) Result {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	var err error
	var certExpiresAt time.Time
	switch kind {
	case KindHTTP:
		certExpiresAt, err = checkHTTP(ctx, target, options)
	case KindQUIC:
		certExpiresAt, err = checkQUIC(ctx, target, options.IgnoreTLSErrors)
	case KindSMTP:
		certExpiresAt, err = checkSMTP(ctx, target, options.IgnoreTLSErrors)
	case KindPostgres:
		err = checkPostgres(ctx, target)
	case KindTCP:
		err = checkTCP(ctx, target)
	case KindDNS:
		err = checkDNS(ctx, target)
	case KindPing:
		err = checkPing(ctx, target)
	case KindContainer:
		err = checkContainer(ctx, target)
	default:
		err = fmt.Errorf("unknown monitor kind %q", kind)
	}
	result := Result{OK: err == nil, Latency: time.Since(start), CertExpiresAt: certExpiresAt}
	if err == nil {
		return result
	}
	result.Error = err.Error()
	if errors.Is(err, context.DeadlineExceeded) {
		result.Error = fmt.Sprintf("no answer within %s", timeout)
	}
	return result
}

// checkHTTP also reports when the server's certificate expires, for HTTPS targets.
func checkHTTP(ctx context.Context, target string, options HTTPOptions) (certExpiresAt time.Time, err error) {
	codes, err := parseHTTPStatusCodes(options.AcceptedStatusCodes)
	if err != nil {
		return certExpiresAt, err
	}
	headers, err := ParseHTTPHeaders(options.Headers)
	if err != nil {
		return certExpiresAt, err
	}
	proxy, err := ParseSOCKSProxy(options.SOCKSProxy)
	if err != nil {
		return certExpiresAt, err
	}
	method := cmp.Or(options.Method, http.MethodGet)
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return certExpiresAt, err
	}
	req.Header.Set("User-Agent", "uppies")
	maps.Copy(req.Header, headers)
	client := httpClient
	if options.IgnoreTLSErrors {
		client = insecureHTTPClient
	}
	if proxy != nil || options.DANE {
		transport := cmp.Or(client.Transport, http.DefaultTransport).(*http.Transport).Clone()
		if proxy != nil {
			transport.Proxy = http.ProxyURL(proxy)
		}
		if options.DANE {
			transport.TLSClientConfig, err = daneTLSConfig(ctx, req.URL)
			if err != nil {
				return certExpiresAt, err
			}
		}
		defer transport.CloseIdleConnections()
		configured := *client
		configured.Transport = transport
		client = &configured
	}
	if len(codes) > 0 || len(headers) > 0 || options.DANE {
		configured := *client
		configured.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			// A redirect explicitly accepted by the monitor is itself the response to check.
			if codes.accepts(req.Response.StatusCode) {
				return http.ErrUseLastResponse
			}
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			// The TLSA records were looked up for the first origin and do not cover another one.
			if options.DANE && !sameHTTPOrigin(req.URL, via[0].URL) {
				return errors.New("stopped at a redirect to another origin, which the tlsa records do not cover")
			}
			// Any custom header could carry a credential, regardless of its name.
			if len(headers) > 0 && !sameHTTPOrigin(req.URL, via[0].URL) {
				for name := range headers {
					req.Header.Del(name)
				}
				req.Header.Set("User-Agent", "uppies")
			}
			return nil
		}
		client = &configured
	}
	resp, err := client.Do(req)
	if err != nil {
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			// Drop the "Get <url>:" prefix. The timeline already names the monitor.
			return certExpiresAt, urlErr.Err
		}
		return certExpiresAt, err
	}
	defer func() {
		err = errors.Join(err, resp.Body.Close())
	}()
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		certExpiresAt = resp.TLS.PeerCertificates[0].NotAfter
	}

	if !codes.accepts(resp.StatusCode) {
		return certExpiresAt, fmt.Errorf("status %d", resp.StatusCode)
	}
	keyword := options.Keyword
	if keyword == "" {
		return certExpiresAt, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxKeywordBody))
	if err != nil {
		return certExpiresAt, fmt.Errorf("read body: %w", err)
	}
	if !bytes.Contains(body, []byte(keyword)) {
		return certExpiresAt, fmt.Errorf("keyword %q not found in the response", keyword)
	}
	return certExpiresAt, nil
}

// checkDNS passes when the name resolves to at least one address.
func checkDNS(ctx context.Context, target string) error {
	addresses, err := net.DefaultResolver.LookupHost(ctx, target)
	if err != nil {
		if dnsErr, ok := errors.AsType[*net.DNSError](err); ok {
			if dnsErr.IsNotFound {
				return errors.New("the name does not resolve")
			}
			return errors.New(dnsErr.Err)
		}
		return err
	}
	if len(addresses) == 0 {
		return errors.New("the name resolves to no address")
	}
	return nil
}

// pingSequence gives each echo request its own number, so a late reply to an
// earlier ping is not taken for the answer to this one.
var pingSequence atomic.Uint32

// checkPing sends one ICMP echo request over IPv4 and waits for its reply.
// It uses an unprivileged datagram socket, which Linux and macOS allow
// without root. Linux limits it to the groups in net.ipv4.ping_group_range.
func checkPing(ctx context.Context, target string) (err error) {
	addresses, err := net.DefaultResolver.LookupIP(ctx, "ip4", target)
	if err != nil || len(addresses) == 0 {
		return errors.New("the name has no IPv4 address")
	}
	conn, err := icmp.ListenPacket("udp4", "0.0.0.0")
	if err != nil {
		return fmt.Errorf("open a ping socket: %w", err)
	}
	defer func() {
		err = errors.Join(err, conn.Close())
	}()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return err
		}
	}

	sequence := int(pingSequence.Add(1) & 0xffff)
	request := icmp.Message{Type: ipv4.ICMPTypeEcho, Body: &icmp.Echo{Seq: sequence, Data: []byte("uppies")}}
	packet, err := request.Marshal(nil)
	if err != nil {
		return err
	}
	if _, err := conn.WriteTo(packet, &net.UDPAddr{IP: addresses[0]}); err != nil {
		return err
	}
	buffer := make([]byte, 1500)
	for {
		n, _, err := conn.ReadFrom(buffer)
		if err != nil {
			if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
				return context.DeadlineExceeded
			}
			return err
		}
		const icmpv4 = 1 // protocol number, needed to parse the reply
		reply, err := icmp.ParseMessage(icmpv4, buffer[:n])
		if err != nil {
			return err
		}
		echo, isEcho := reply.Body.(*icmp.Echo)
		if reply.Type == ipv4.ICMPTypeEchoReply && isEcho && echo.Seq == sequence {
			return nil
		}
	}
}

func checkTCP(ctx context.Context, target string) error {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", target)
	if err != nil {
		if opErr, ok := errors.AsType[*net.OpError](err); ok {
			// Drop the "dial tcp <addr>:" prefix for the same reason as above.
			return opErr.Err
		}
		return err
	}
	return conn.Close()
}
