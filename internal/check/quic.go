package check

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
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
	addresses, err := net.DefaultResolver.LookupHost(ctx, host)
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
	deadline, _ := ctx.Deadline()
	dialErr := errors.New("the name resolves to no address")
	for i, address := range addresses {
		// Leave part of the remaining deadline for other addresses.
		budget := time.Until(deadline) / time.Duration(len(addresses)-i)
		attempt, cancel := context.WithTimeout(ctx, budget)
		conn, err := endpoint.Dial(attempt, "udp", net.JoinHostPort(address, port), config)
		cancel()
		if err == nil {
			if certificates := conn.ConnectionState().PeerCertificates; len(certificates) > 0 {
				return certificates[0].NotAfter, nil
			}
			return time.Time{}, nil
		}
		dialErr = err
	}
	return time.Time{}, dialErr
}
