package check

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/quic"
)

func numericHostPort(target string) (host, port string, err error) {
	host, port, err = net.SplitHostPort(target)
	number, parseErr := strconv.ParseUint(port, 10, 16)
	if err != nil || parseErr != nil || number == 0 || host == "" || strings.ContainsAny(host, "/\\@?# \t\r\n\x00") {
		return "", "", errors.New("use a host and a numeric port from 1 to 65535")
	}
	return host, port, nil
}

func parseQUICTarget(target string) (host, port, alpn string, err error) {
	alpn = "h3"
	if strings.HasPrefix(target, "quic://") {
		endpoint, err := url.Parse(target)
		if err != nil || endpoint.User != nil || endpoint.Path != "" || strings.Contains(target, "#") {
			return "", "", "", errors.New("use host:port or a quic://host:port?alpn=protocol URL")
		}
		if endpoint.RawQuery != "" {
			query, err := url.ParseQuery(endpoint.RawQuery)
			if err != nil || len(query) != 1 || len(query["alpn"]) != 1 {
				return "", "", "", errors.New("the QUIC URL accepts one alpn parameter")
			}
			alpn = query.Get("alpn")
			if len(alpn) == 0 || len(alpn) > 255 {
				return "", "", "", errors.New("the QUIC ALPN must have 1 to 255 bytes")
			}
		}
		target = endpoint.Host
	}
	host, port, err = numericHostPort(target)
	return host, port, alpn, err
}

func checkQUIC(ctx context.Context, target string, ignoreTLSErrors bool) (time.Time, error) {
	host, port, alpn, err := parseQUICTarget(target)
	if err != nil {
		return time.Time{}, err
	}
	// Endpoint.Dial resolves names without a context, so give it numeric addresses.
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return time.Time{}, err
	}
	endpoint, err := quic.Listen("udp", ":0", nil)
	if err != nil {
		return time.Time{}, err
	}
	defer func() {
		cleanup, cancel := context.WithCancel(ctx)
		cancel()
		// Close still joins the endpoint's goroutines with a canceled context.
		_ = endpoint.Close(cleanup)
	}()
	serverName, _, _ := strings.Cut(host, "%")
	config := &quic.Config{
		HandshakeTimeout: -1, // The monitor's context sets the deadline.
		TLSConfig: &tls.Config{
			ServerName: serverName, NextProtos: []string{alpn},
			MinVersion: tls.VersionTLS13, InsecureSkipVerify: ignoreTLSErrors,
		},
	}
	conn, err := dialQUIC(ctx, endpoint, addresses, port, config)
	if err != nil {
		return time.Time{}, err
	}
	if certificates := conn.ConnectionState().PeerCertificates; len(certificates) > 0 {
		return certificates[0].NotAfter, nil
	}
	return time.Time{}, nil
}

func dialQUIC(ctx context.Context, endpoint *quic.Endpoint, addresses []netip.Addr, port string, config *quic.Config) (*quic.Conn, error) {
	if len(addresses) == 0 {
		return nil, errors.New("the name resolves to no address")
	}
	var primary, fallback []netip.Addr
	firstIPv4 := addresses[0].Unmap().Is4()
	for _, address := range addresses {
		if address.Unmap().Is4() == firstIPv4 {
			primary = append(primary, address)
		} else {
			fallback = append(fallback, address)
		}
	}
	if len(fallback) == 0 {
		return dialQUICFamily(ctx, endpoint, primary, port, config)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		conn *quic.Conn
		err  error
	}
	results := make(chan result, 2)
	primaryFailed := make(chan struct{})
	go func() {
		conn, err := dialQUICFamily(ctx, endpoint, primary, port, config)
		if err != nil {
			close(primaryFailed)
		}
		results <- result{conn, err}
	}()
	go func() {
		// Give the preferred family a head start. A fast failure skips the delay.
		timer := time.NewTimer(250 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-primaryFailed:
		case <-ctx.Done():
		}
		conn, err := dialQUICFamily(ctx, endpoint, fallback, port, config)
		results <- result{conn, err}
	}()

	first := <-results
	if first.err == nil {
		cancel()
	}
	second := <-results
	if first.err == nil {
		return first.conn, nil
	}
	if second.err == nil {
		return second.conn, nil
	}
	return nil, preferQUICError(first.err, second.err)
}

func dialQUICFamily(ctx context.Context, endpoint *quic.Endpoint, addresses []netip.Addr, port string, config *quic.Config) (*quic.Conn, error) {
	deadline, _ := ctx.Deadline()
	var dialErr error
	for i, address := range addresses {
		if err := ctx.Err(); err != nil {
			return nil, preferQUICError(dialErr, err)
		}
		// Give each address at least two seconds when the shared deadline allows it.
		budget := max(2*time.Second, time.Until(deadline)/time.Duration(len(addresses)-i))
		attempt, cancel := context.WithTimeout(ctx, budget)
		conn, err := endpoint.Dial(attempt, "udp", net.JoinHostPort(address.String(), port), config)
		cancel()
		if err == nil {
			return conn, nil
		}
		dialErr = preferQUICError(dialErr, err)
	}
	return nil, dialErr
}

func preferQUICError(first, second error) error {
	if first == nil || errors.Is(first, context.DeadlineExceeded) || errors.Is(first, context.Canceled) {
		return second
	}
	return first
}
