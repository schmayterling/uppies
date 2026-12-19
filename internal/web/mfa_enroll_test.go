package web

import (
	"context"
	"encoding/base32"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"crypto/rand"

	"uppies/internal/store"
)

var recoveryCodePattern = regexp.MustCompile(`[A-Z2-7]{4}-[A-Z2-7]{4}-[A-Z2-7]{4}-[A-Z2-7]{4}-[A-Z2-7]{4}-[A-Z2-7]{4}-[A-Z2-7]{4}-[A-Z2-7]{4}`)

func postFormBody(t *testing.T, resp *http.Response) (int, string) {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func extractMFASecret(t *testing.T, body string) []byte {
	t.Helper()
	start := strings.Index(body, `id="mfa-secret">`)
	if start < 0 {
		t.Fatalf("enroll page has no secret: %.300s", body)
	}
	rest := body[start+len(`id="mfa-secret">`):]
	end := strings.Index(rest, "<")
	encoded := rest[:end]
	for len(encoded)%8 != 0 {
		encoded += "="
	}
	secret, err := base32.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode secret %q: %v", encoded, err)
	}
	return secret
}

func currentCode(secret []byte) string {
	return hotpCode(secret, uint64(time.Now().Unix()/30), 6)
}

func TestProfileMFAEnrollmentFlow(t *testing.T) {
	s := newSiteWithOptions(t, Options{MFAEncryptionKey: testMFAKey})
	ctx := context.Background()
	if err := s.store.CreateUserWithRole(ctx, "ed", "", store.RoleEditor, hashPassword("editor-password-1"), 1); err != nil {
		t.Fatal(err)
	}
	editor := loginUserForTest(t, s, "ed", "editor-password-1")

	status, body := s.get(t, editor, "/editor/profile/mfa/enroll")
	if status != http.StatusOK || !strings.Contains(body, `name="current"`) {
		t.Fatalf("enroll page: got %d, want 200 with current-password field", status)
	}
	// Wrong current password cannot start enrollment.
	resp, err := editor.PostForm(s.server.URL+"/editor/profile/mfa/enroll", url.Values{"current": {"not-my-password"}})
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := postFormBody(t, resp); status != http.StatusUnprocessableEntity {
		t.Fatalf("enroll start wrong current: got %d, want 422", status)
	}
	// Correct current reveals the secret once.
	resp, err = editor.PostForm(s.server.URL+"/editor/profile/mfa/enroll", url.Values{"current": {"editor-password-1"}})
	if err != nil {
		t.Fatal(err)
	}
	status, body = postFormBody(t, resp)
	if status != http.StatusOK {
		t.Fatalf("enroll start: got %d, want 200", status)
	}
	secret := extractMFASecret(t, body)
	if !strings.Contains(body, "otpauth://totp/Uppies:") {
		t.Fatal("enroll page missing otpauth URL")
	}
	// Confirm with the current code.
	resp, err = editor.PostForm(s.server.URL+"/editor/profile/mfa/enroll", url.Values{"code": {currentCode(secret)}})
	if err != nil {
		t.Fatal(err)
	}
	status, body = postFormBody(t, resp)
	if status != http.StatusOK {
		t.Fatalf("enroll confirm: got %d, want 200 with recovery codes", status)
	}
	code := recoveryCodePattern.FindString(body)
	if code == "" {
		t.Fatalf("confirm response has no recovery code:\n%.500s", body)
	}
	editorID, _, _ := s.store.UserPasswordHash(ctx, "ed")
	state, err := s.store.MFAState(ctx, editorID)
	if err != nil || !state.Enrolled() {
		t.Fatalf("state after enroll: %+v err=%v, want enrolled", state, err)
	}

	// Fresh login now challenges, and the recovery code works exactly once.
	browser := newOIDCBrowser(t)
	s.post(t, browser, "/admin/login", url.Values{"username": {"ed"}, "password": {"editor-password-1"}}, nil)
	resp2 := s.post(t, browser, "/admin/login/mfa", url.Values{"code": {code}}, nil)
	if resp2.StatusCode != http.StatusSeeOther {
		t.Fatalf("recovery code login: got %d, want 303", resp2.StatusCode)
	}
	browser2 := newOIDCBrowser(t)
	s.post(t, browser2, "/admin/login", url.Values{"username": {"ed"}, "password": {"editor-password-1"}}, nil)
	if resp := s.post(t, browser2, "/admin/login/mfa", url.Values{"code": {code}}, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("reused recovery code: got %d, want 422", resp.StatusCode)
	}
}

func TestMandatoryAdminEnrollmentFlow(t *testing.T) {
	s := newSiteWithOptions(t, Options{MFAEncryptionKey: testMFAKey})
	browser := newOIDCBrowser(t)
	resp := s.post(t, browser, "/admin/login", url.Values{
		"username": {"may"}, "password": {"correct-horse-battery"},
	}, nil)
	if resp.Header.Get("Location") != "/admin/login/mfa/enroll" {
		t.Fatalf("admin login divert: got %d to %q, want enroll", resp.StatusCode, resp.Header.Get("Location"))
	}
	status, body := s.get(t, browser, "/admin/login/mfa/enroll")
	if status != http.StatusOK {
		t.Fatalf("mandatory enroll page: got %d, want 200", status)
	}
	secret := extractMFASecret(t, body)
	resp2, err := browser.PostForm(s.server.URL+"/admin/login/mfa/enroll", url.Values{"code": {currentCode(secret)}})
	if err != nil {
		t.Fatal(err)
	}
	status, body = postFormBody(t, resp2)
	if status != http.StatusOK || recoveryCodePattern.FindString(body) == "" {
		t.Fatalf("mandatory enroll confirm: got %d, want 200 with recovery codes:\n%.300s", status, body)
	}
	if status, _ := s.get(t, browser, "/overview"); status != http.StatusOK {
		t.Fatalf("overview after mandatory enrollment: got %d, want signed in", status)
	}
	// Next login goes to the challenge, not enrollment.
	browser2 := newOIDCBrowser(t)
	resp = s.post(t, browser2, "/admin/login", url.Values{
		"username": {"may"}, "password": {"correct-horse-battery"},
	}, nil)
	if resp.Header.Get("Location") != "/admin/login/mfa" {
		t.Fatalf("second login: got %d to %q, want the MFA challenge", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestAdminGateRedirectsUnenrolledSession(t *testing.T) {
	s := newSiteWithOptions(t, Options{MFAEncryptionKey: testMFAKey})
	ctx := context.Background()
	raw := rand.Text()
	now := time.Now()
	if err := s.store.CreateSession(ctx, hashToken(raw), mayID(t, s), now.UnixMilli(), now.Add(24*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, CheckRedirect: noRedirect}
	jar.SetCookies(mustURL(t, s.server.URL+"/"), []*http.Cookie{{Name: sessionCookie, Value: raw}})
	status, _ := s.get(t, client, "/overview")
	respStatus := status
	// s.get follows no redirects on this client? It uses client.Get which
	// uses CheckRedirect=noRedirect, so a 303 surfaces directly.
	if respStatus != http.StatusSeeOther {
		t.Fatalf("unenrolled admin session: got %d, want 303 to enrollment", respStatus)
	}
	resp, err := client.Get(s.server.URL + "/overview")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.Header.Get("Location") != "/admin/profile/mfa/enroll" {
		t.Fatalf("gate redirect: got %q, want /admin/profile/mfa/enroll", resp.Header.Get("Location"))
	}
}

func TestMFADisableRequiresStepUpAndCode(t *testing.T) {
	s := newSiteWithOptions(t, Options{MFAEncryptionKey: testMFAKey})
	ctx := context.Background()
	if err := s.store.CreateUserWithRole(ctx, "ed2", "", store.RoleEditor, hashPassword("editor-password-2"), 1); err != nil {
		t.Fatal(err)
	}
	secret := []byte("12345678901234567890")
	edID, _, _ := s.store.UserPasswordHash(ctx, "ed2")
	enrollUserForTest(t, s, edID, secret)
	// Sign in through the challenge.
	browser := newOIDCBrowser(t)
	s.post(t, browser, "/admin/login", url.Values{"username": {"ed2"}, "password": {"editor-password-2"}}, nil)
	s.post(t, browser, "/admin/login/mfa", url.Values{"code": {currentCode(secret)}}, nil)
	if status, _ := s.get(t, browser, "/overview"); status != http.StatusOK {
		t.Fatalf("signed in via MFA: got %d, want 200", status)
	}
	// Wrong code refuses to disable.
	form := url.Values{"current": {"editor-password-2"}, "code": {"000000"}}
	if currentCode(secret) == "000000" {
		form.Set("code", "999999")
	}
	if resp := s.post(t, browser, "/editor/profile/mfa/disable", form, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("disable wrong code: got %d, want 422", resp.StatusCode)
	}
	if state, _ := s.store.MFAState(ctx, edID); !state.Enrolled() {
		t.Fatal("MFA disabled despite wrong code")
	}
	// Correct password + code disables and revokes other sessions.
	raw2 := rand.Text()
	if err := s.store.CreateSession(ctx, hashToken(raw2), edID, time.Now().UnixMilli(), time.Now().Add(24*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	// The login above consumed the current step (replay guard), so
	// disable with the next step's code, still inside the ±1 window.
	form.Set("code", hotpCode(secret, uint64(time.Now().Unix()/30)+1, 6))
	resp := s.post(t, browser, "/editor/profile/mfa/disable", form, nil)
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "done=mfa-disabled") {
		t.Fatalf("disable: got %d to %q, want 303 done=mfa-disabled", resp.StatusCode, resp.Header.Get("Location"))
	}
	if state, _ := s.store.MFAState(ctx, edID); state.Enrolled() {
		t.Fatal("MFA still enrolled after disable")
	}
	if _, err := s.store.SessionUser(ctx, hashToken(raw2), time.Now().UnixMilli()); err == nil {
		t.Fatal("other session survived MFA disable")
	}
}

func TestMFAEnrollWithoutKeyExplainsSetup(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	if err := s.store.CreateUserWithRole(ctx, "ed3", "", store.RoleEditor, hashPassword("editor-password-3"), 1); err != nil {
		t.Fatal(err)
	}
	editor := loginUserForTest(t, s, "ed3", "editor-password-3")
	status, body := s.get(t, editor, "/editor/profile/mfa/enroll")
	if status != http.StatusOK || !strings.Contains(body, "not configured") {
		t.Fatalf("enroll without key: got %d, want 200 explaining not configured", status)
	}
}

func TestResetMFAClearsEnrollmentAndSessions(t *testing.T) {
	s := newSiteWithOptions(t, Options{MFAEncryptionKey: testMFAKey})
	ctx := context.Background()
	if err := ResetMFA(ctx, s.store, "nobody"); err == nil {
		t.Fatal("ResetMFA for unknown account succeeded, want error")
	}
	secret := []byte("12345678901234567890")
	enrollUserForTest(t, s, mayID(t, s), secret)
	raw := rand.Text()
	now := time.Now()
	if err := s.store.CreateSession(ctx, hashToken(raw), mayID(t, s), now.UnixMilli(), now.Add(time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := ResetMFA(ctx, s.store, "may"); err != nil {
		t.Fatal(err)
	}
	if state, _ := s.store.MFAState(ctx, mayID(t, s)); state.Enrolled() {
		t.Fatal("still enrolled after ResetMFA")
	}
	if _, err := s.store.SessionUser(ctx, hashToken(raw), now.UnixMilli()); err == nil {
		t.Fatal("session survived ResetMFA")
	}
}
