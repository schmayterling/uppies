package web

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// parseTrustedProxies parses a comma-separated list of IPs or CIDRs
// (UPPIES_TRUSTED_PROXIES) whose X-Forwarded-* headers may be honored.
// An empty value trusts nobody, which is the secure default: forwarded
// headers are only meaningful when the direct peer is a known proxy.
func parseTrustedProxies(raw string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(part); err == nil {
			prefixes = append(prefixes, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(part)
		if err != nil {
			return nil, fmt.Errorf("invalid trusted proxy %q: %w", part, err)
		}
		prefixes = append(prefixes, netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen()))
	}
	return prefixes, nil
}

func (s *Server) isTrustedAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	return slices.ContainsFunc(s.trustedProxies, func(p netip.Prefix) bool {
		return p.Contains(addr)
	})
}

// remoteHost returns the host part of RemoteAddr.
func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) remoteAddr(r *http.Request) (netip.Addr, bool) {
	host := remoteHost(r)
	addr, err := netip.ParseAddr(host)
	return addr, err == nil
}

// trustedProxy reports whether the direct peer is a configured proxy whose
// X-Forwarded-* headers may be honored.
func (s *Server) trustedProxy(r *http.Request) bool {
	addr, ok := s.remoteAddr(r)
	return ok && s.isTrustedAddr(addr)
}

// isHTTPS reports whether the request arrived over TLS, directly or via a
// trusted proxy reporting the original scheme (AUTH-07).
func (s *Server) isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !s.trustedProxy(r) {
		return false
	}
	proto, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	return strings.EqualFold(strings.TrimSpace(proto), "https")
}

// clientAddress returns the client IP used for rate-limit keys. Unless the
// direct peer is a trusted proxy, X-Forwarded-For is spoofable and ignored;
// behind a trusted proxy the first untrusted hop from the right wins.
func (s *Server) clientAddress(r *http.Request) string {
	if !s.trustedProxy(r) {
		return remoteHost(r)
	}
	parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	var leftmost string
	for i := len(parts) - 1; i >= 0; i-- {
		addr, err := netip.ParseAddr(strings.TrimSpace(parts[i]))
		if err != nil {
			continue
		}
		leftmost = addr.String()
		if !s.isTrustedAddr(addr) {
			return leftmost
		}
	}
	if leftmost != "" {
		return leftmost
	}
	return remoteHost(r)
}
