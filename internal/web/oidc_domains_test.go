package web

import (
	"strings"
	"testing"
)

func TestNormalizeOIDCAllowedDomains(t *testing.T) {
	got, err := normalizeOIDCAllowedDomains(" Example.COM \nexample.com, café.example")
	if err != nil {
		t.Fatal(err)
	}
	if want := "example.com\nxn--caf-dma.example"; got != want {
		t.Fatalf("normalized domains = %q, want %q", got, want)
	}
}

func TestNormalizeOIDCAllowedDomainsRejectsInvalidInput(t *testing.T) {
	for _, input := range []string{
		"*.example.com", ".example.com", "https://example.com", "user@example.com",
		"bad domain", "example.com/path", "example.com.", "com", "co.uk",
	} {
		t.Run(input, func(t *testing.T) {
			if _, err := normalizeOIDCAllowedDomains(input); err == nil {
				t.Fatalf("invalid domain %q was accepted", input)
			}
		})
	}
}

func TestEmailDomainAllowedRequiresVerifiedExactMatch(t *testing.T) {
	tests := []struct {
		name, email, domains string
		verified             bool
		want                 bool
	}{
		{"case insensitive", "person@EXAMPLE.COM", "example.com", true, true},
		{"subdomain is not implicit", "person@ops.example.com", "example.com", true, false},
		{"lookalike suffix", "person@example.com.attacker.test", "example.com", true, false},
		{"unverified address", "person@example.com", "example.com", false, false},
		{"empty list denies", "person@example.com", "", true, false},
		{"malformed email", "not-an-email", "example.com", true, false},
		{"multiple at signs", "person@other.test@example.com", "example.com", true, false},
		{"whitespace in address", "person name@example.com", "example.com", true, false},
		{"local part too long", strings.Repeat("a", 65) + "@example.com", "example.com", true, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := emailDomainAllowed(test.email, test.verified, test.domains)
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Fatalf("emailDomainAllowed(%q, %t, %q) = %t, want %t",
					test.email, test.verified, test.domains, got, test.want)
			}
		})
	}
}
