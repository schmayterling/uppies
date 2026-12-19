package web

import (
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
// the embedded common/breached list. The list itself lands with the
// next commit in this stack; until then the set is empty.
func isCommonPassword(password string) bool {
	_, bad := breachedPasswords[normalizePassword(password)]
	return bad
}

func normalizePassword(password string) string {
	return strings.ToLower(strings.TrimSpace(password))
}

var breachedPasswords = map[string]struct{}{}
