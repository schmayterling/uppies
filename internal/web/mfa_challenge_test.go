package web

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"uppies/internal/store"
)

var testMFAKey = base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))

func enrollUserForTest(t *testing.T, s *site, userID int64, secret []byte) {
	t.Helper()
	key, err := parseMFAKey(testMFAKey)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := encryptTOTPSecret(key, userID, secret)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	nowMs := time.Now().UnixMilli()
	if err := s.store.SetMFAPending(ctx, userID, enc, nowMs+600000); err != nil {
		t.Fatal(err)
	}
	if err := s.store.ConfirmMFA(ctx, userID, 0, nowMs); err != nil {
		t.Fatal(err)
	}
}

func mayID(t *testing.T, s *site) int64 {
	t.Helper()
	id, _, err := s.store.UserPasswordHash(context.Background(), "may")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestEnrolledLoginRequiresSecondFactor(t *testing.T) {
	s := newSiteWithOptions(t, Options{MFAEncryptionKey: testMFAKey})
	secret := []byte("12345678901234567890")
	enrollUserForTest(t, s, mayID(t, s), secret)

	browser := newOIDCBrowser(t)
	resp := s.post(t, browser, "/admin/login", url.Values{
		"username": {"may"}, "password": {"correct-horse-battery"},
	}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/admin/login/mfa" {
		t.Fatalf("enrolled login: got %d to %q, want 303 to the MFA challenge", resp.StatusCode, resp.Header.Get("Location"))
	}
	if strings.Contains(resp.Header.Get("Set-Cookie"), sessionCookie+"=") {
		t.Fatalf("challenge must not issue a session cookie: %q", resp.Header.Get("Set-Cookie"))
	}
	pendingCookies := browser.Jar.Cookies(mustURL(t, s.server.URL+"/admin/login/mfa"))
	if len(pendingCookies) != 1 || pendingCookies[0].Name != mfaPendingCookie {
		t.Fatalf("pending cookies: %+v, want one %s", pendingCookies, mfaPendingCookie)
	}
	if status, _ := s.get(t, browser, "/overview"); status != http.StatusSeeOther {
		t.Fatalf("overview before second factor: got %d, want 303 to login", status)
	}

	// Wrong code is refused generically; the challenge survives.
	code := hotpCode(secret, uint64(time.Now().Unix()/30), 6)
	wrongCode := "999999"
	if code == wrongCode {
		wrongCode = "000000"
	}
	if resp := s.post(t, browser, "/admin/login/mfa", url.Values{"code": {wrongCode}}, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("wrong code: got %d, want 422", resp.StatusCode)
	}
	// Correct code completes sign-in.
	resp = s.post(t, browser, "/admin/login/mfa", url.Values{"code": {code}}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/overview" {
		t.Fatalf("correct code: got %d to %q, want 303 /overview", resp.StatusCode, resp.Header.Get("Location"))
	}
	if status, _ := s.get(t, browser, "/overview"); status != http.StatusOK {
		t.Fatalf("overview after second factor: got %d, want 200", status)
	}

	// Replaying the same code on a fresh challenge is rejected (step guard).
	browser2 := newOIDCBrowser(t)
	s.post(t, browser2, "/admin/login", url.Values{
		"username": {"may"}, "password": {"correct-horse-battery"},
	}, nil)
	if resp := s.post(t, browser2, "/admin/login/mfa", url.Values{"code": {code}}, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("replayed code: got %d, want 422", resp.StatusCode)
	}
}

func TestMFAChallengeTokenIsNotASession(t *testing.T) {
	s := newSiteWithOptions(t, Options{MFAEncryptionKey: testMFAKey})
	enrollUserForTest(t, s, mayID(t, s), []byte("12345678901234567890"))
	browser := newOIDCBrowser(t)
	resp := s.post(t, browser, "/admin/login", url.Values{
		"username": {"may"}, "password": {"correct-horse-battery"},
	}, nil)
	var pending string
	for _, c := range resp.Cookies() {
		if c.Name == mfaPendingCookie {
			pending = c.Value
		}
	}
	if pending == "" {
		t.Fatalf("no pending cookie in %q", resp.Header.Get("Set-Cookie"))
	}
	// Presenting the challenge token as the session cookie must not work.
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	attacker := &http.Client{Jar: jar, CheckRedirect: noRedirect}
	jar.SetCookies(mustURL(t, s.server.URL+"/"), []*http.Cookie{{Name: sessionCookie, Value: pending}})
	if status, _ := s.get(t, attacker, "/overview"); status != http.StatusSeeOther {
		t.Fatalf("challenge token as session cookie: got %d, want 303 to login", status)
	}
}

func TestAdminWithoutMFAIsDivertedToEnrollment(t *testing.T) {
	s := newSiteWithOptions(t, Options{MFAEncryptionKey: testMFAKey})
	browser := newOIDCBrowser(t)
	resp := s.post(t, browser, "/admin/login", url.Values{
		"username": {"may"}, "password": {"correct-horse-battery"},
	}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/admin/login/mfa/enroll" {
		t.Fatalf("unenrolled admin login: got %d to %q, want 303 to mandatory enrollment", resp.StatusCode, resp.Header.Get("Location"))
	}
	if strings.Contains(resp.Header.Get("Set-Cookie"), sessionCookie+"=") {
		t.Fatalf("mandatory-enroll divert must not issue a session: %q", resp.Header.Get("Set-Cookie"))
	}
}

func TestUnenrolledNonAdminLoginUnchanged(t *testing.T) {
	s := newSiteWithOptions(t, Options{MFAEncryptionKey: testMFAKey})
	ctx := context.Background()
	if err := s.store.CreateUserWithRole(ctx, "viewer1", "", store.RoleViewer, hashPassword("viewer-password-1"), 1); err != nil {
		t.Fatal(err)
	}
	browser := newOIDCBrowser(t)
	resp := s.post(t, browser, "/admin/login", url.Values{
		"username": {"viewer1"}, "password": {"viewer-password-1"},
	}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/overview" {
		t.Fatalf("unenrolled viewer login: got %d to %q, want direct 303 /overview", resp.StatusCode, resp.Header.Get("Location"))
	}
}
