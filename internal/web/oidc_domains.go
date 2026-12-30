package web

import (
	"context"
	"errors"
	"slices"
	"strings"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

const (
	maxOIDCAllowedDomains     = 100
	maxOIDCAllowedDomainsSize = 4096
)

func normalizeOIDCAllowedDomains(raw string) (string, error) {
	if len(raw) > maxOIDCAllowedDomainsSize {
		return "", errors.New("allowed domains are too long")
	}
	seen := make(map[string]bool)
	var domains []string
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ','
	}) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		domain, err := normalizeEmailDomain(part)
		if err != nil {
			return "", err
		}
		if seen[domain] {
			continue
		}
		seen[domain] = true
		domains = append(domains, domain)
		if len(domains) > maxOIDCAllowedDomains {
			return "", errors.New("use no more than 100 allowed domains")
		}
	}
	slices.Sort(domains)
	return strings.Join(domains, "\n"), nil
}

func normalizeEmailDomain(domain string) (string, error) {
	if domain == "" || strings.HasSuffix(domain, ".") {
		return "", errors.New("enter a domain name without a trailing dot")
	}
	ascii, err := idna.Lookup.ToASCII(domain)
	if err != nil {
		return "", errors.New("enter a valid email domain")
	}
	ascii = strings.ToLower(ascii)
	if !strings.Contains(ascii, ".") {
		return "", errors.New("enter a fully qualified email domain")
	}
	if len(ascii) > 253 {
		return "", errors.New("email domains must be at most 253 characters")
	}
	suffix, _ := publicsuffix.PublicSuffix(ascii)
	if suffix == ascii {
		return "", errors.New("enter an email domain, not a public suffix")
	}
	for _, label := range strings.Split(ascii, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errors.New("enter a valid email domain")
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return "", errors.New("enter a valid email domain")
			}
		}
	}
	return ascii, nil
}

func emailDomainAllowed(email string, verified bool, allowedDomains string) (bool, error) {
	domains, err := normalizeOIDCAllowedDomains(allowedDomains)
	if err != nil {
		return false, err
	}
	if len(domains) == 0 || !verified || len(email) > 320 ||
		strings.IndexFunc(email, func(r rune) bool { return r <= 0x20 || r == 0x7f }) >= 0 {
		return false, nil
	}
	at := strings.LastIndexByte(email, '@')
	if at <= 0 || at > 64 || at == len(email)-1 || strings.Contains(email[:at], "@") {
		return false, nil
	}
	domain, err := normalizeEmailDomain(email[at+1:])
	if err != nil {
		return false, nil
	}
	return slices.Contains(strings.Split(domains, "\n"), domain), nil
}

func (s *Server) oidcEmailAllowed(ctx context.Context, email string, verified bool) (bool, error) {
	if s.oidcAllowedDomainsOverride != "" {
		return emailDomainAllowed(email, verified, s.oidcAllowedDomainsOverride)
	}
	settings, err := s.store.Instance(ctx)
	if err != nil {
		return false, err
	}
	return emailDomainAllowed(email, verified, settings.OIDCAllowedDomains)
}
