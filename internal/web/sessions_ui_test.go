package web

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

var sessionHashPattern = regexp.MustCompile(`name="token_hash" value="([0-9a-f]{64})"`)

func TestProfileListsAndRevokesSessions(t *testing.T) {
	s := newSite(t)
	other := loginUserForTest(t, s, "may", "correct-horse-battery")

	_, profile := s.get(t, s.admin, "/admin/profile")
	if !strings.Contains(profile, "signed-in sessions") {
		t.Fatalf("profile missing sessions section:\n%.400s", profile)
	}
	if !strings.Contains(profile, "127.0.0.1") {
		t.Error("profile sessions should show the client IP recorded at sign-in")
	}
	if !strings.Contains(profile, "this device") {
		t.Error("profile should mark the current session as this device")
	}
	hashes := sessionHashPattern.FindAllStringSubmatch(profile, -1)
	if len(hashes) != 1 {
		t.Fatalf("revoke forms = %d, want exactly 1 (the other session)", len(hashes))
	}
	otherHash := hashes[0][1]

	resp := s.post(t, s.admin, "/admin/profile/sessions/revoke", url.Values{"token_hash": {otherHash}}, nil)
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "done=session-revoked") {
		t.Fatalf("revoke session: got %d to %q, want 303 done=session-revoked", resp.StatusCode, resp.Header.Get("Location"))
	}
	if status, _ := s.get(t, other, "/overview"); status != http.StatusSeeOther {
		t.Fatalf("revoked browser overview: got %d, want 303 to login", status)
	}
	if status, _ := s.get(t, s.admin, "/overview"); status != http.StatusOK {
		t.Fatalf("acting browser overview: got %d, want 200 (current session kept)", status)
	}

	// Revoke-others clears any remaining sibling sessions.
	third := loginUserForTest(t, s, "may", "correct-horse-battery")
	if resp := s.post(t, s.admin, "/admin/profile/sessions/revoke-others", url.Values{}, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("revoke others: got %d, want 303", resp.StatusCode)
	}
	if status, _ := s.get(t, third, "/overview"); status != http.StatusSeeOther {
		t.Fatalf("third browser after revoke-others: got %d, want 303", status)
	}
	if status, _ := s.get(t, s.admin, "/overview"); status != http.StatusOK {
		t.Fatalf("acting browser after revoke-others: got %d, want 200", status)
	}
}
