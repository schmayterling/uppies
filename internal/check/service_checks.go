package check

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

func numericHostPort(target string) (host, port string, err error) {
	host, port, err = net.SplitHostPort(target)
	number, parseErr := strconv.ParseUint(port, 10, 16)
	if err != nil || parseErr != nil || number == 0 || host == "" || strings.ContainsAny(host, "/\\@?# \t\r\n\x00") {
		return "", "", errors.New("use a host and a numeric port from 1 to 65535")
	}
	return host, port, nil
}

func probeService(ctx context.Context, addr string, probe func(net.Conn) error) error {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err == nil {
		defer conn.Close()
		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		defer stop()
		err = probe(conn)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if opErr, ok := errors.AsType[*net.OpError](err); ok {
		return opErr.Err
	}
	return err
}

func parseSMTPTarget(target string) (host, port string, implicitTLS bool, err error) {
	target, implicitTLS = strings.CutPrefix(target, "smtps://")
	host, port, err = numericHostPort(target)
	if err != nil {
		err = errors.New("use host:port or smtps://host:port with a numeric port from 1 to 65535")
	}
	return host, port, implicitTLS, err
}

func checkSMTP(ctx context.Context, target string, ignoreTLSErrors bool) (time.Time, error) {
	host, port, implicitTLS, err := parseSMTPTarget(target)
	if err != nil {
		return time.Time{}, err
	}
	var certExpiresAt time.Time
	err = probeService(ctx, net.JoinHostPort(host, port), func(conn net.Conn) error {
		if implicitTLS {
			serverName, _, _ := strings.Cut(host, "%")
			secured := tls.Client(conn, &tls.Config{
				ServerName: serverName, MinVersion: tls.VersionTLS12, InsecureSkipVerify: ignoreTLSErrors,
			})
			if err := secured.HandshakeContext(ctx); err != nil {
				return err
			}
			if certificates := secured.ConnectionState().PeerCertificates; len(certificates) > 0 {
				certExpiresAt = certificates[0].NotAfter
			}
			conn = secured
		}
		// Use an address literal when the monitor has no configured mail hostname.
		ip := conn.LocalAddr().(*net.TCPAddr).IP
		literal := "[" + ip.String() + "]"
		if ip.To4() == nil {
			literal = "[IPv6:" + ip.String() + "]"
		}
		// Bound how much data a peer can send in the greeting and hello replies.
		reader := textproto.NewReader(bufio.NewReader(io.LimitReader(conn, 16<<10)))
		if _, err := readSMTPCode(reader, 220); err != nil {
			return fmt.Errorf("smtp greeting: %w", err)
		}
		hello := func(command string) (int, error) {
			if _, err := io.WriteString(conn, command+" "+literal+"\r\n"); err != nil {
				return 0, err
			}
			return readSMTPCode(reader, 250)
		}
		code, err := hello("EHLO")
		if code == 500 || code == 502 {
			_, err = hello("HELO")
		}
		if err != nil {
			return fmt.Errorf("smtp hello: %w", err)
		}
		// The hello reply determines health. End the SMTP session with QUIT.
		_, _ = io.WriteString(conn, "QUIT\r\n")
		return nil
	})
	return certExpiresAt, err
}

func readSMTPCode(reader *textproto.Reader, expected int) (int, error) {
	code, _, err := reader.ReadResponse(0)
	if _, ok := errors.AsType[textproto.ProtocolError](err); ok {
		return code, errors.New("malformed SMTP reply")
	}
	if err == nil && code != expected {
		err = fmt.Errorf("unexpected SMTP reply %d", code)
	}
	return code, err
}

func checkPostgres(ctx context.Context, target string) error {
	host, port, err := numericHostPort(target)
	if err != nil {
		return err
	}
	return probeService(ctx, net.JoinHostPort(host, port), func(conn net.Conn) error {
		packet, err := (&pgproto3.SSLRequest{}).Encode(nil)
		if err != nil {
			return err
		}
		if _, err := conn.Write(packet); err != nil {
			return err
		}
		// A PostgreSQL listener sends a single S or N and waits for the client.
		// Read room for a second byte to distinguish replies from service banners.
		var answer [2]byte
		n, err := conn.Read(answer[:])
		if err != nil {
			return err
		}
		if n != 1 || (answer[0] != 'S' && answer[0] != 'N') {
			return errors.New("the server did not answer the PostgreSQL startup probe")
		}
		return nil
	})
}
