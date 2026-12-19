package web

import (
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
		wantOK := utf8.RuneCountInString(password) >= minPasswordLen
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
