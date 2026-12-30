package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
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
	minPasswordLen  = 10

	maxLoginFailures         = 5
	maxUserLoginFailures     = 20
	loginAttemptWindow       = 5 * time.Minute
	maxOIDCStarts            = 10
	maxPasswordResetAttempts = 5
	maxTrackedClients        = 10_000
)

// attemptLimiter bounds authentication attempts per client or account.
type attemptLimiter struct {
	mu         sync.Mutex
	attempts   map[string][]time.Time
	limit      int
	nextExpiry time.Time
}

func newAttemptLimiter(limit int) *attemptLimiter {
	return &attemptLimiter{attempts: make(map[string][]time.Time), limit: limit}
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
	if _, exists := l.attempts[client]; exists || len(l.attempts) < maxTrackedClients {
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
	if len(l.attempts) < maxTrackedClients {
		return true
	}
	l.nextExpiry = first
	return false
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

func clientAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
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
	if err := s.store.CreateSession(ctx, hashToken(token), userID, now.UnixMilli(), expires.UnixMilli()); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		// A reverse proxy that terminates TLS reports the original scheme in this header.
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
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
		s.log.Error("read instance settings", "path", r.URL.Path, "error", err)
		return c
	}
	c.Brand, c.AuthLayout, c.AuthBackground = instance.Name, instance.LoginLayout, instance.LoginBackground
	c.Logo = s.logoVersion(r.Context())
	if c.AuthBackground != "image" {
		return c
	}
	c.AuthImage, err = s.store.InstanceImageVersion(r.Context(), store.ImageLoginBackground)
	if err != nil {
		s.log.Error("read sign-in background", "path", r.URL.Path, "error", err)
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
	s.render(w, r, http.StatusOK, "setup.html", credentialsPage{Chrome: s.signInChrome(r, "set up uppies")})
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	username := strings.TrimSpace(r.PostForm.Get("username"))
	password := r.PostForm.Get("password")
	page := credentialsPage{Chrome: s.signInChrome(r, "set up uppies"), Username: username}
	switch {
	case username == "" || len(username) > 64:
		page.Problem = "enter a username of up to 64 bytes."
	case len(password) < minPasswordLen:
		page.Problem = "choose a password of at least 10 characters."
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
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	userID, _, err := s.store.UserPasswordHash(r.Context(), username)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.startSession(r.Context(), w, r, userID); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/overview", http.StatusSeeOther)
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
	client := clientAddress(r)
	userKey := "user:" + strings.ToLower(username)
	if s.loginAttempts.blocked(client, s.now()) || s.userLoginAttempts.blocked(userKey, s.now()) {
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
	if unknownUser || passwordDisabled || !matches {
		s.loginAttempts.recordAttempt(client, s.now())
		s.userLoginAttempts.recordAttempt(userKey, s.now())
		page.Problem = "that username and password do not match."
		s.render(w, r, http.StatusUnauthorized, "login.html", page)
		return
	}
	if err := s.startSession(r.Context(), w, r, userID); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/overview", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		if err := s.store.DeleteSession(r.Context(), hashToken(cookie.Value)); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	s.expireSessionCookie(w, r)
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}
