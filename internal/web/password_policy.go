package web

import (
	_ "embed" // common_passwords.txt is compiled in
	"fmt"
	"strings"
	"unicode/utf8"
)

// minPasswordLen is the minimum password length in runes. 15 matches
// NIST SP 800-63B guidance for passwords without a second factor
// (AUTH-02); it may drop to 8 once MFA enrollment is mandatory.
const minPasswordLen = 15

// passwordProblem returns why a candidate new password is refused, or
// "" when it is acceptable. It is only called at password-setting
// sites, never on verify paths, so existing shorter passwords keep
// working for sign-in and can still be changed away from.
func passwordProblem(password string) string {
	if utf8.RuneCountInString(password) < minPasswordLen {
		return fmt.Sprintf("choose a password of at least %d characters.", minPasswordLen)
	}
	if isCommonPassword(password) {
		return "that password is too common or appears in known breaches. choose another."
	}
	return ""
}

// isCommonPassword reports whether the normalized password appears in
// the embedded common/breached list.
func isCommonPassword(password string) bool {
	_, bad := breachedPasswords[normalizePassword(password)]
	return bad
}

func normalizePassword(password string) string {
	return strings.ToLower(strings.TrimSpace(password))
}

// common_passwords.txt lists commonly used and breached passwords
// (lower-case, one per line), a curated selection from widely
// published top-password corpora; see THIRD_PARTY.md. It is embedded
// so enforcement works offline on self-hosted installs.
//
//go:embed common_passwords.txt
var commonPasswordList string

var breachedPasswords = func() map[string]struct{} {
	set := make(map[string]struct{})
	for _, password := range strings.Fields(commonPasswordList) {
		set[password] = struct{}{}
	}
	return set
}()
