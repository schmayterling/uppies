package web

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"uppies/internal/store"
)

// These tests pin the accessibility contract of the auth forms
// (WCAG 2.2: 1.3.1 info/labels, 1.3.5 identify input purpose,
// 3.3.1 error identification, 4.1.2 name/role/value) as static
// structure. They decide the static-decidable class only; live
// announcement behavior is covered by the role="alert" error
// partial asserted at the end of this file's challenge test.

var (
	inputIDPattern     = regexp.MustCompile(`<input[^>]*\bid="([^"]+)"`)
	describedByPattern = regexp.MustCompile(`aria-describedby="([^"]+)"`)
)

// assertInputsLabelled fails when any input on the page lacks a
// programmatically associated label, or an aria-describedby target
// does not exist.
func assertInputsLabelled(t *testing.T, page string) {
	t.Helper()
	for _, match := range inputIDPattern.FindAllStringSubmatch(page, -1) {
		id := match[1]
		if !strings.Contains(page, `for="`+id+`"`) {
			t.Errorf("input #%s has no associated <label for>", id)
		}
	}
	for _, match := range describedByPattern.FindAllStringSubmatch(page, -1) {
		for _, ref := range strings.Fields(match[1]) {
			if !strings.Contains(page, `id="`+ref+`"`) {
				t.Errorf("aria-describedby target #%s does not exist", ref)
			}
		}
	}
}

func TestAuthFormsAccessibilityContract(t *testing.T) {
	// Unauthenticated pages: setup (fresh raw site) and login.
	raw := newRawSite(t, Options{})
	_, setup := raw.get(t, raw.anonymous, "/admin/setup")
	assertInputsLabelled(t, setup)
	if !strings.Contains(setup, `autocomplete="new-password"`) {
		t.Error("setup password must declare autocomplete=new-password (WCAG 1.3.5)")
	}
	if !strings.Contains(setup, `autocomplete="username"`) {
		t.Error("setup username must declare autocomplete=username")
	}
	if !strings.Contains(setup, "<footer") {
		t.Error("auth layout footer must be a <footer> landmark (WCAG 1.3.1/region)")
	}

	s := newSite(t)
	_, login := s.get(t, s.anonymous, "/admin/login")
	assertInputsLabelled(t, login)
	if !strings.Contains(login, `autocomplete="current-password"`) {
		t.Error("login password must declare autocomplete=current-password")
	}
}

func TestMFAFormsAccessibilityContract(t *testing.T) {
	s := newSiteWithOptions(t, Options{MFAEncryptionKey: testMFAKey})
	ctx := context.Background()
	if err := s.store.CreateUserWithRole(ctx, "ed", "", store.RoleEditor, hashPassword("editor-password-1"), 1); err != nil {
		t.Fatal(err)
	}
	editor := loginUserForTest(t, s, "ed", "editor-password-1")

	// Enrollment start page (signed-in): current-password step-up.
	_, enroll := s.get(t, editor, "/editor/profile/mfa/enroll")
	assertInputsLabelled(t, enroll)
	if !strings.Contains(enroll, `autocomplete="current-password"`) {
		t.Error("enrollment step-up must declare autocomplete=current-password")
	}

	// Start enrollment and inspect the secret/code page.
	resp, err := editor.PostForm(s.server.URL+"/editor/profile/mfa/enroll", url.Values{"current": {"editor-password-1"}})
	if err != nil {
		t.Fatal(err)
	}
	_, enrollSecret := postFormBody(t, resp)
	assertInputsLabelled(t, enrollSecret)
	if !strings.Contains(enrollSecret, `autocomplete="one-time-code"`) || !strings.Contains(enrollSecret, `inputmode="numeric"`) {
		t.Error("verification code must be a single one-time-code numeric input")
	}
	if !strings.Contains(enrollSecret, `id="mfa-secret"`) {
		t.Error("enrollment must expose the manual-entry secret text alternative")
	}
	secret := extractMFASecret(t, enrollSecret)
	resp, err = editor.PostForm(s.server.URL+"/editor/profile/mfa/enroll", url.Values{"code": {currentCode(secret)}})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = postFormBody(t, resp)

	// Challenge page: single code field, labelled, with hint wiring.
	browser := newOIDCBrowser(t)
	s.post(t, browser, "/admin/login", url.Values{"username": {"ed"}, "password": {"editor-password-1"}}, nil)
	_, challenge := s.get(t, browser, "/admin/login/mfa")
	assertInputsLabelled(t, challenge)
	if !strings.Contains(challenge, `autocomplete="one-time-code"`) {
		t.Error("challenge code must declare autocomplete=one-time-code")
	}

	// Wrong code: error is announced via role=alert (error partial).
	badCode := "999999"
	if currentCode(secret) == badCode {
		badCode = "000000"
	}
	respBad, err := browser.PostForm(s.server.URL+"/admin/login/mfa", url.Values{"code": {badCode}})
	if err != nil {
		t.Fatal(err)
	}
	_, challengeErr := postFormBody(t, respBad)
	if !strings.Contains(challengeErr, `role="alert"`) {
		t.Error("challenge error must use role=alert for announcement")
	}
}
