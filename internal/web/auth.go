package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"uppies/internal/store"
)

const (
	sessionCookie   = "uppies_session"
	sessionLifetime = 30 * 24 * time.Hour

	maxLoginFailures         = 5
	loginAttemptWindow       = 5 * time.Minute
	maxOIDCStarts            = 10
	maxPasswordResetAttempts = 5
	// maxTrackedClients bounds the limiter's memory. At the cap, expired
	// entries are evicted; if none can be freed, new keys fail closed
	// rather than evicting live blocks (AUTH-03).
	maxTrackedClients = 10_000
)

// attemptLimiter bounds authentication attempts per key (client IP or
// account) inside a sliding window. The stored recent-attempt count for
// any key never exceeds limit, even under concurrent failures.
type attemptLimiter struct {
	mu         sync.Mutex
	attempts   map[string][]time.Time
	limit      int
	maxClients int
	nextExpiry time.Time
}

func newAttemptLimiter(limit int) *attemptLimiter {
	return &attemptLimiter{attempts: make(map[string][]time.Time), limit: limit, maxClients: maxTrackedClients}
}

func limiterKey(client string) string {
	addr, err := netip.ParseAddr(client)
	if err != nil {
		return client
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return addr.String()
	}
	prefix, err := addr.Prefix(64)
	if err != nil {
		return client
	}
	return prefix.String()
}

// blocked reports whether the limiter can accept another attempt.
func (l *attemptLimiter) blocked(client string, now time.Time) bool {
	client = limiterKey(client)
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.admitLocked(client, now) || len(l.recent(client, now)) >= l.limit
}

// reset clears a single key without disturbing other clients.
func (l *attemptLimiter) reset(client string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.attempts, limiterKey(client))
	l.nextExpiry = time.Time{}
}

func (l *attemptLimiter) recordAttempt(client string, now time.Time) {
	l.allowAttempt(client, now)
}

// allowAttempt atomically records one attempt unless the client reached its limit.
func (l *attemptLimiter) allowAttempt(client string, now time.Time) bool {
	client = limiterKey(client)
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.admitLocked(client, now) {
		return false
	}
	recent := l.recent(client, now)
	if len(recent) >= l.limit {
		return false
	}
	l.attempts[client] = append(recent, now)
	return true
}

// Only an expired key can make room. At capacity, remember the first
// possible expiry so rejected requests do not repeatedly scan the table.
func (l *attemptLimiter) admitLocked(client string, now time.Time) bool {
	if _, exists := l.attempts[client]; exists || len(l.attempts) < l.maxClients {
		return true
	}
	if now.Before(l.nextExpiry) {
		return false
	}
	var first time.Time
	for key, attempts := range l.attempts {
		latest := slices.MaxFunc(attempts, time.Time.Compare)
		expiry := latest.Add(loginAttemptWindow)
		if !expiry.After(now) {
			delete(l.attempts, key)
		} else if first.IsZero() || expiry.Before(first) {
			first = expiry
		}
	}
	if len(l.attempts) < l.maxClients {
		return true
	}
	l.nextExpiry = first
	return false
}

// accountKey normalizes a submitted username into an account-limiter key.
// Lookup in the store is exact-match, so merging case variants here can
// only over-block shared spellings, never under-block.
func accountKey(username string) string {
	return "acct:" + strings.ToLower(strings.TrimSpace(username))
}

func userKey(userID int64) string {
	return fmt.Sprintf("uid:%d", userID)
}

// accountBlocked/record/reset wrap the persisted per-account login
// counter (AUTH-03 phase 2): failures survive restarts and are shared
// across instances, unlike the in-memory per-IP limiter.
func (s *Server) accountBlocked(ctx context.Context, account string, now time.Time) (bool, error) {
	return s.store.LoginAttemptBlocked(ctx, account, now.UnixMilli(), maxLoginFailures)
}

func (s *Server) recordAccountFailure(ctx context.Context, account string, now time.Time) error {
	return s.store.RecordLoginFailure(ctx, account, now.UnixMilli())
}

func (s *Server) resetAccountFailures(ctx context.Context, account string) error {
	return s.store.ResetLoginFailures(ctx, account)
}

type stepUpOutcome int

const (
	stepUpOK stepUpOutcome = iota
	stepUpBad
	stepUpLimited
	stepUpSSOOnly // account has no local password to re-verify with
)

// checkStepUp re-verifies the acting user's current password from the
// "current" form field, throttled per IP and per account like login
// (AUTH-06). SSO-only accounts report stepUpSSOOnly; callers must
// fail closed for them (or use a fresh IdP assertion flow).
func (s *Server) checkStepUp(r *http.Request, userID int64) (stepUpOutcome, error) {
	hash, err := s.store.PasswordHashByID(r.Context(), userID)
	if err != nil {
		return stepUpBad, err
	}
	if hash == store.OIDCPasswordDisabledHash {
		// SSO-only account: a fresh IdP step-up proof is the
		// re-authentication (single-use, AUTH-06).
		if cookie, err := r.Cookie(stepUpCookie); err == nil && cookie.Value != "" {
			used, err := s.store.ConsumeAuthStepUp(r.Context(), userID, hashToken(cookie.Value), s.now().UnixMilli())
			if err != nil {
				return stepUpBad, err
			}
			if used {
				return stepUpOK, nil
			}
		}
		return stepUpSSOOnly, nil
	}
	client := s.clientAddress(r)
	account := userKey(userID)
	now := s.now()
	acctBlocked, err := s.accountBlocked(r.Context(), account, now)
	if err != nil {
		return stepUpBad, err
	}
	if s.loginAttempts.blocked(client, now) || acctBlocked {
		return stepUpLimited, nil
	}
	matches, err := verifyRequestPassword(r.Context(), hash, r.PostForm.Get("current"))
	if err != nil {
		return stepUpBad, err
	}
	if !matches {
		s.loginAttempts.recordAttempt(client, now)
		if err := s.recordAccountFailure(r.Context(), account, now); err != nil {
			return stepUpBad, err
		}
		return stepUpBad, nil
	}
	return stepUpOK, nil
}

// auditAuth emits one structured authentication audit event (AUTH-04):
// actor, outcome, client IP, and caller-supplied non-secret attributes.
// Callers must never pass passwords, tokens, hashes, codes, or URLs.
func (s *Server) auditAuth(r *http.Request, event string, actorID int64, outcome, reason string, attrs ...any) {
	args := []any{"event", event, "outcome", outcome, "client_ip", s.clientAddress(r)}
	if reason != "" {
		args = append(args, "reason", reason)
	}
	if actorID != 0 {
		args = append(args, "actor_user_id", actorID)
	}
	args = append(args, attrs...)
	if outcome == "success" {
		s.log.Info(event, args...)
	} else {
		s.log.Warn(event, args...)
	}
}

// recent returns client's attempts inside the window. The caller holds mu.
func (l *attemptLimiter) recent(client string, now time.Time) []time.Time {
	var kept []time.Time
	for _, at := range l.attempts[client] {
		if now.Sub(at) < loginAttemptWindow {
			kept = append(kept, at)
		}
	}
	return kept
}

// notifySecurity best-effort emails a security notice to the user's
// address (AUTH-14). A missing mailer/address or a send failure never
// rolls back the completed change; failures are logged.
func (s *Server) notifySecurity(ctx context.Context, user store.User, subject, body string) {
	if s.mailer == nil || user.Email == "" {
		return
	}
	if err := s.mailer.SendSecurityNotice(ctx, user.Email, user.Username, subject, body); err != nil {
		s.log.Error("security notice email", "user_id", user.ID, "error", err)
	}
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

type authenticatedAccountKey struct{}

type authenticatedAccount struct {
	user      store.User
	tokenHash string
}

func requestAccount(r *http.Request) (authenticatedAccount, bool) {
	account, ok := r.Context().Value(authenticatedAccountKey{}).(authenticatedAccount)
	return account, ok
}

func withRequestAccount(r *http.Request, account authenticatedAccount) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), authenticatedAccountKey{}, account))
}

func (s *Server) accountForRequest(r *http.Request) (authenticatedAccount, bool, error) {
	if account, ok := requestAccount(r); ok {
		return account, true, nil
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return authenticatedAccount{}, false, nil
	}
	tokenHash := hashToken(cookie.Value)
	user, err := s.store.SessionAccount(r.Context(), tokenHash, s.now().UnixMilli())
	if errors.Is(err, store.ErrNotFound) {
		return authenticatedAccount{}, false, nil
	}
	if err != nil {
		return authenticatedAccount{}, false, err
	}
	return authenticatedAccount{user: user, tokenHash: tokenHash}, true, nil
}

// signedIn reports whether the request carries a live session.
func (s *Server) signedIn(r *http.Request) (bool, error) {
	_, _, ok, err := s.sessionUser(r)
	return ok, err
}

// sessionUser returns the account behind the request's session and the hash
// of its session token. ok is false when there is no live session.
func (s *Server) sessionUser(r *http.Request) (userID int64, tokenHash string, ok bool, err error) {
	if account, ok := requestAccount(r); ok {
		return account.user.ID, account.tokenHash, true, nil
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return 0, "", false, nil
	}
	tokenHash = hashToken(cookie.Value)
	userID, err = s.store.SessionUser(r.Context(), tokenHash, s.now().UnixMilli())
	if errors.Is(err, store.ErrNotFound) {
		return 0, "", false, nil
	}
	return userID, tokenHash, err == nil, err
}

func (s *Server) isSSOOnlyAccount(ctx context.Context, userID int64) bool {
	hash, err := s.store.PasswordHashByID(ctx, userID)
	return err == nil && hash == store.OIDCPasswordDisabledHash
}

// mfaGateExempt lists paths an unenrolled admin may still reach: the
// enrollment flow itself and logout.
func mfaGateExempt(path string) bool {
	return path == "/admin/logout" || strings.HasPrefix(path, "/admin/profile/mfa/")
}

// requireRoles admits signed-in users with one of the listed roles.
func (s *Server) requireRoles(next http.HandlerFunc, roles ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, ok, err := s.accountForRequest(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !ok {
			http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
			return
		}
		user := account.user
		if _, cached := requestAccount(r); !cached {
			r = withRequestAccount(r, account)
		}
		for _, role := range roles {
			if user.Role == role {
				// Mandatory admin enrollment gate (AUTH-01): admins must
				// enroll a second factor when a key is configured, even
				// on sessions minted before enrollment existed.
				// SSO-only admins are exempt (no local password to
				// confirm enrollment with; their IdP owns assurance).
				if user.Role == store.RoleAdmin && s.mfaKey != nil && !user.MFAEnrolled && !mfaGateExempt(r.URL.Path) &&
					!s.isSSOOnlyAccount(r.Context(), user.ID) {
					http.Redirect(w, r, "/admin/profile/mfa/enroll", http.StatusSeeOther)
					return
				}
				next(w, r)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		s.render(w, r, http.StatusForbidden, "error.html", errorPage{
			Chrome:  s.adminChrome(r, "not allowed"),
			Heading: "you do not have access to this page.",
			Message: "ask an administrator if you need access.",
		})
	})
}

func (s *Server) requireAdmin(next http.HandlerFunc) http.Handler {
	return s.requireRoles(next, store.RoleAdmin)
}

func (s *Server) requireSignedIn(next http.HandlerFunc) http.Handler {
	return s.requireRoles(next, store.RoleAdmin, store.RoleEditor, store.RoleViewer)
}

func (s *Server) requireMonitorEditor(next http.HandlerFunc) http.Handler {
	return s.requireRoles(next, store.RoleAdmin, store.RoleEditor)
}

func (s *Server) requireMonitorReader(next http.HandlerFunc) http.Handler {
	return s.requireRoles(next, store.RoleAdmin, store.RoleEditor, store.RoleViewer)
}

func (s *Server) startSession(ctx context.Context, w http.ResponseWriter, r *http.Request, userID int64) error {
	token := rand.Text()
	now := s.now()
	expires := now.Add(sessionLifetime)
	if err := s.store.CreateSessionInfo(ctx, hashToken(token), userID, now.UnixMilli(), expires.UnixMilli(), s.clientAddress(r), r.UserAgent()); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		// Secure behind direct TLS or a trusted proxy reporting HTTPS (proxy.go).
		Secure: s.isHTTPS(r),
	})
	return nil
}

// signInChrome is the chrome of the sign-in and setup pages, laid out the way
// the instance settings say. When the settings cannot be read the page still
// has to open, so it falls back to the plain centred card.
func (s *Server) signInChrome(r *http.Request, title string) chrome {
	c := chrome{Title: title, Auth: true, AuthLayout: "centered", AuthBackground: "plain", Favicon: s.faviconAddress(r.Context())}
	instance, err := s.store.Instance(r.Context())
	if err != nil {
		s.log.Error("read instance settings", "path", logPath(r), "error", err)
		return c
	}
	c.Brand, c.AuthLayout, c.AuthBackground = instance.Name, instance.LoginLayout, instance.LoginBackground
	c.Logo = s.logoVersion(r.Context())
	if c.AuthBackground != "image" {
		return c
	}
	c.AuthImage, err = s.store.InstanceImageVersion(r.Context(), store.ImageLoginBackground)
	if err != nil {
		s.log.Error("read sign-in background", "path", logPath(r), "error", err)
	}
	if c.AuthImage == 0 {
		c.AuthBackground = "gradient"
	}
	return c
}

// credentialsPage is the data of setup.html and login.html.
type credentialsPage struct {
	Chrome      chrome
	Username    string
	Problem     string
	Notice      string
	OIDCEnabled bool
	// SetupTokenRequired shows the setup-code field on setup.html.
	SetupTokenRequired bool
}

// setupTokenOK reports whether the presented setup code matches the
// configured UPPIES_SETUP_TOKEN. Unset means the historical open
// first-run flow (loopback installs). Both sides are hashed first so
// the constant-time compare never leaks length (AUTH-27).
func (s *Server) setupTokenOK(provided string) bool {
	if s.setupToken == "" {
		return true
	}
	return subtle.ConstantTimeCompare([]byte(hashToken(provided)), []byte(hashToken(s.setupToken))) == 1
}

func (s *Server) handleSetupForm(w http.ResponseWriter, r *http.Request) {
	exists, err := s.store.HasUsers(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if exists {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	s.render(w, r, http.StatusOK, "setup.html", credentialsPage{Chrome: s.signInChrome(r, "set up uppies"), SetupTokenRequired: s.setupToken != ""})
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	exists, err := s.store.HasUsers(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if exists {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	username := strings.TrimSpace(r.PostForm.Get("username"))
	password := r.PostForm.Get("password")
	page := credentialsPage{Chrome: s.signInChrome(r, "set up uppies"), Username: username, SetupTokenRequired: s.setupToken != ""}
	client := s.clientAddress(r)
	now := s.now()
	if s.loginAttempts.blocked(client, now) {
		page.Problem = "too many failed attempts. wait five minutes and try again."
		w.Header().Set("Retry-After", "300")
		s.render(w, r, http.StatusTooManyRequests, "setup.html", page)
		return
	}
	if !s.setupTokenOK(r.PostForm.Get("setup_token")) {
		s.loginAttempts.recordAttempt(client, now)
		s.auditAuth(r, "setup", 0, "failure", "bad_setup_token", "username", username)
		page.Problem = "that setup code is not right."
		s.render(w, r, http.StatusForbidden, "setup.html", page)
		return
	}
	switch {
	case username == "" || len(username) > 64:
		page.Problem = "enter a username of up to 64 bytes."
	case passwordProblem(password) != "":
		page.Problem = passwordProblem(password)
	}
	if page.Problem != "" {
		s.render(w, r, http.StatusUnprocessableEntity, "setup.html", page)
		return
	}

	created, err := s.store.CreateFirstUser(r.Context(), username, hashPassword(password), s.now().UnixMilli())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !created {
		s.auditAuth(r, "setup", 0, "failure", "already_setup", "username", username)
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	userID, _, err := s.store.UserPasswordHash(r.Context(), username)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.afterFirstFactor(w, r, userID, "/overview", "setup", "username", username)
}

func (s *Server) handleLoginForm(w http.ResponseWriter, r *http.Request) {
	exists, err := s.store.HasUsers(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !exists {
		http.Redirect(w, r, "/admin/setup", http.StatusSeeOther)
		return
	}
	page := credentialsPage{Chrome: s.signInChrome(r, "sign in"), OIDCEnabled: s.oidc != nil}
	switch r.URL.Query().Get("oidc") {
	case "failed":
		page.Problem = "single sign-on could not be completed. try again or use your password."
	case "domain":
		page.Problem = "SSO requires a configured allowed email domain and a verified address at that domain. ask an administrator for access."
	}
	if r.URL.Query().Get("reset") == "done" {
		page.Notice = "your password was reset. sign in with your new password."
	}
	if r.URL.Query().Get("email") == "done" {
		page.Notice = "your email address was updated. sign in."
	}
	s.render(w, r, http.StatusOK, "login.html", page)
}

// decoyHash is checked when the username is unknown, so that a wrong username
// takes as long to reject as a wrong password.
var decoyHash = hashPassword("uppies decoy password")

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	username := strings.TrimSpace(r.PostForm.Get("username"))
	page := credentialsPage{Chrome: s.signInChrome(r, "sign in"), Username: username, OIDCEnabled: s.oidc != nil}
	client := s.clientAddress(r)
	account := accountKey(username)
	now := s.now()
	acctBlocked, acctErr := s.accountBlocked(r.Context(), account, now)
	if acctErr != nil {
		s.fail(w, r, acctErr)
		return
	}
	if s.loginAttempts.blocked(client, now) || acctBlocked {
		s.auditAuth(r, "login", 0, "throttled", "rate_limited", "username", username)
		page.Problem = "too many failed attempts. wait five minutes and try again."
		w.Header().Set("Retry-After", "300")
		s.render(w, r, http.StatusTooManyRequests, "login.html", page)
		return
	}

	userID, hash, err := s.store.UserPasswordHash(r.Context(), username)
	unknownUser := errors.Is(err, store.ErrNotFound)
	if err != nil && !unknownUser {
		s.fail(w, r, err)
		return
	}
	passwordDisabled := hash == store.OIDCPasswordDisabledHash
	if unknownUser || passwordDisabled {
		hash = decoyHash
	}
	matches, err := verifyRequestPassword(r.Context(), hash, r.PostForm.Get("password"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	reason := "bad_password"
	if unknownUser {
		reason = "unknown_user"
	} else if passwordDisabled {
		reason = "password_disabled"
	}
	if unknownUser || passwordDisabled || !matches {
		s.auditAuth(r, "login", userID, "failure", reason, "username", username)
		s.loginAttempts.recordAttempt(client, now)
		if err := s.recordAccountFailure(r.Context(), account, now); err != nil {
			s.fail(w, r, err)
			return
		}
		page.Problem = "that username and password do not match."
		s.render(w, r, http.StatusUnauthorized, "login.html", page)
		return
	}
	if err := s.resetAccountFailures(r.Context(), account); err != nil {
		s.fail(w, r, err)
		return
	}
	s.afterFirstFactor(w, r, userID, "/overview", "login", "username", username)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	var actorID int64
	var actorName string
	if account, ok := requestAccount(r); ok {
		actorID, actorName = account.user.ID, account.user.Username
	}
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		if err := s.store.DeleteSession(r.Context(), hashToken(cookie.Value)); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	s.auditAuth(r, "logout", actorID, "success", "", "username", actorName)
	s.expireSessionCookie(w, r)
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}
