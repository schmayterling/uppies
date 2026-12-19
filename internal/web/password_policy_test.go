package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

func TestPasswordProblemLengthBoundary(t *testing.T) {
	cases := []struct {
		password string
		wantOK   bool
	}{
		{"", false},
		{"short", false},
		{strings.Repeat("a", 14), false},
		{strings.Repeat("a", 15), true},
		{"correct-horse-battery", true},
		// Runes, not bytes: 15 two-byte runes pass, 14 three-byte runes fail.
		{strings.Repeat("é", 15), true},
		{strings.Repeat("€", 14), false},
		{strings.Repeat("€", 15), true},
	}
	for _, tc := range cases {
		problem := passwordProblem(tc.password)
		if tc.wantOK && problem != "" {
			t.Errorf("passwordProblem(%d runes) = %q, want accept", utf8.RuneCountInString(tc.password), problem)
		}
		if !tc.wantOK && problem == "" {
			t.Errorf("passwordProblem(%d runes) = accept, want reject", utf8.RuneCountInString(tc.password))
		}
	}
}

func TestPasswordProblemProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		password := rapid.String().Draw(t, "password")
		problem := passwordProblem(password)
		wantOK := utf8.RuneCountInString(password) >= minPasswordLen && !isCommonPassword(password)
		if (problem == "") != wantOK {
			t.Fatalf("passwordProblem(%q) = %q, wantOK=%v (runes=%d)", password, problem, wantOK, utf8.RuneCountInString(password))
		}
	})
}

func TestPasswordTemplatesRequireFifteenCharacters(t *testing.T) {
	s := newSite(t)
	_, profile := s.get(t, s.admin, "/admin/profile")
	if !strings.Contains(profile, `minlength="15"`) {
		t.Error("profile password fields must advertise minlength=15")
	}
	if strings.Contains(profile, `minlength="10"`) {
		t.Error("profile password fields still advertise minlength=10")
	}
}

func TestCommonPasswordListIsEnforced(t *testing.T) {
	checked := 0
	for password := range breachedPasswords {
		if utf8.RuneCountInString(password) < minPasswordLen {
			continue
		}
		checked++
		problem := passwordProblem(password)
		if !strings.Contains(problem, "too common") {
			t.Errorf("listed password %q: problem = %q, want too-common rejection", password, problem)
		}
		// Case and surrounding-whitespace variants normalize to the same entry.
		if problem := passwordProblem(strings.ToUpper(password)); !strings.Contains(problem, "too common") {
			t.Errorf("uppercase variant of %q: problem = %q, want too-common rejection", password, problem)
		}
	}
	if checked == 0 {
		t.Fatal("no blocklisted passwords at or above the length floor; list is ineffective")
	}
	// Handler surface: creating a user with a listed password is refused.
	s := newSite(t)
	form := url.Values{"username": {"recycled"}, "password": {"123456789012345"}}
	if resp := s.post(t, s.admin, "/admin/users", form, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("create user with breached password: got %d, want 422", resp.StatusCode)
	}
}

func TestPasswordMeterHintsPresent(t *testing.T) {
	s := newSite(t)
	_, profile := s.get(t, s.admin, "/admin/profile")
	if !strings.Contains(profile, `data-password-meter="new"`) {
		t.Error("profile new-password field must carry a data-password-meter hint")
	}
	_, users := s.get(t, s.admin, "/admin/users")
	if !strings.Contains(users, "data-password-meter=") {
		t.Error("users page password fields must carry data-password-meter hints")
	}
}
