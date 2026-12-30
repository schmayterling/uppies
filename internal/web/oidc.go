package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"uppies/internal/identity"
	"uppies/internal/store"
)

const (
	oidcStateCookie   = "uppies_oidc_state"
	oidcStateLifetime = 10 * time.Minute
	// stepUpCookie carries a single-use IdP step-up proof (AUTH-06
	// SSO-only path); the raw token is never a session credential.
	stepUpCookie   = "uppies_stepup"
	stepUpLifetime = 10 * time.Minute
)

func randomOIDCToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func (s *Server) handleOIDCStart(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		http.NotFound(w, r)
		return
	}
	s.startOIDCFlow(w, r, 0, safeLocalRedirect(r.URL.Query().Get("next")))
}

func (s *Server) handleOIDCLinkStart(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		http.NotFound(w, r)
		return
	}
	userID, _, ok, err := s.sessionUser(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !ok {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	profile, err := s.profilePathForUserID(r.Context(), userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	client := s.clientAddress(r)
	account := userKey(userID)
	now := s.now()
	acctBlocked, acctErr := s.accountBlocked(r.Context(), account, now)
	if acctErr != nil {
		s.fail(w, r, acctErr)
		return
	}
	if s.loginAttempts.blocked(client, now) || acctBlocked {
		s.auditAuth(r, "oidc_link", userID, "throttled", "rate_limited")
		w.Header().Set("Retry-After", "300")
		http.Redirect(w, r, profile+"?oidc=limited", http.StatusSeeOther)
		return
	}
	passwordHash, err := s.store.PasswordHashByID(r.Context(), userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if passwordHash == store.OIDCPasswordDisabledHash {
		s.auditAuth(r, "oidc_link", userID, "failure", "password_disabled")
		http.Redirect(w, r, profile+"?oidc=password", http.StatusSeeOther)
		return
	}
	matches, err := verifyRequestPassword(r.Context(), passwordHash, r.PostForm.Get("current"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !matches {
		s.auditAuth(r, "oidc_link", userID, "failure", "current_password_mismatch")
		s.loginAttempts.recordAttempt(client, now)
		if err := s.recordAccountFailure(r.Context(), account, now); err != nil {
			s.fail(w, r, err)
			return
		}
		http.Redirect(w, r, profile+"?oidc=password", http.StatusSeeOther)
		return
	}
	s.startOIDCFlow(w, r, userID, profile)
}

func (s *Server) startOIDCFlow(w http.ResponseWriter, r *http.Request, userID int64, returnTo string) {
	s.startOIDCFlowAction(w, r, userID, returnTo, "link", "", "")
}

// startOIDCFlowAction starts a re-authentication flow for a signed-in
// user (SSO-only step-up, AUTH-06): action "unlink" binds the flow to
// one identity to remove; action "stepup" mints a generic step-up
// proof on callback. Both require prompt=login/max_age=0 via the
// identity provider when userID != 0.
func (s *Server) startOIDCFlowAction(w http.ResponseWriter, r *http.Request, userID int64, returnTo, action, targetIssuer, targetSubject string) {
	now := s.now()
	client := s.clientAddress(r)
	if s.oidcStarts.blocked(client, now) {
		event := "oidc_login"
		if userID != 0 {
			event = "oidc_link"
		}
		s.auditAuth(r, event, userID, "throttled", "rate_limited")
		w.Header().Set("Retry-After", "300")
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "too many single sign-on attempts. wait five minutes and try again.", http.StatusTooManyRequests)
		return
	}
	s.oidcStarts.recordAttempt(client, now)
	state, err := randomOIDCToken()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	nonce, err := randomOIDCToken()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	verifier, err := randomOIDCToken()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	authorizationURL, err := s.oidc.AuthorizationURL(r.Context(), state, nonce, verifier, userID != 0)
	if err != nil {
		s.log.Error("start OIDC authorization", "error", err)
		http.Error(w, "single sign-on is temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	expires := now.Add(oidcStateLifetime)
	transaction := store.OIDCTransaction{
		Nonce: nonce, Verifier: verifier, UserID: userID,
		ReturnTo: returnTo, ExpiresAt: expires.UnixMilli(),
		Action: action, TargetIssuer: targetIssuer, TargetSubject: targetSubject,
	}
	if err := s.store.SaveOIDCTransaction(r.Context(), hashToken(state), transaction, now.UnixMilli()); err != nil {
		s.fail(w, r, err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     oidcStateCookie,
		Value:    state,
		Path:     "/auth/oidc/callback",
		Expires:  expires,
		MaxAge:   int(oidcStateLifetime.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isHTTPS(r),
	})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, authorizationURL, http.StatusSeeOther)
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.oidc == nil {
		http.NotFound(w, r)
		return
	}
	state := r.URL.Query().Get("state")
	cookie, cookieErr := r.Cookie(oidcStateCookie)
	s.clearOIDCStateCookie(w, r)
	if state == "" || cookieErr != nil || subtle.ConstantTimeCompare([]byte(state), []byte(cookie.Value)) != 1 {
		s.auditAuth(r, "oidc_login", 0, "failure", "state_mismatch")
		http.Redirect(w, r, "/admin/login?oidc=failed", http.StatusFound)
		return
	}
	transaction, err := s.store.ConsumeOIDCTransaction(r.Context(), hashToken(state), s.now().UnixMilli())
	if errors.Is(err, store.ErrNotFound) {
		s.auditAuth(r, "oidc_login", 0, "failure", "transaction_invalid")
		http.Redirect(w, r, "/admin/login?oidc=failed", http.StatusFound)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if r.URL.Query().Get("error") != "" || r.URL.Query().Get("code") == "" {
		s.redirectOIDCFailure(w, r, transaction, "provider_error", "")
		return
	}
	principal, err := s.oidc.Authenticate(r.Context(), r.URL.Query().Get("code"), transaction.Verifier,
		transaction.Nonce, transaction.UserID != 0)
	if err != nil || principal.Issuer != s.oidc.Issuer() || principal.Subject == "" || len(principal.Subject) > 255 {
		s.redirectOIDCFailure(w, r, transaction, "authenticate_failed", principal.Issuer)
		return
	}
	switch transaction.Action {
	case "unlink":
		s.handleOIDCUnlinkCallback(w, r, transaction, principal)
		return
	case "stepup":
		s.handleOIDCStepUpCallback(w, r, transaction, principal.Issuer)
		return
	}
	allowed, err := s.oidcEmailAllowed(r.Context(), principal.Email, principal.EmailVerified)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !allowed {
		s.redirectOIDCDomainFailure(w, r, transaction, principal.Issuer)
		return
	}
	email := ""
	if principal.EmailVerified && len(principal.Email) <= 320 {
		email = principal.Email
	}
	if transaction.UserID != 0 {
		err := s.store.LinkOIDCIdentity(r.Context(), transaction.UserID,
			principal.Issuer, principal.Subject, email, s.now().UnixMilli())
		if err != nil {
			s.redirectOIDCFailure(w, r, transaction, "link_failed", principal.Issuer)
			return
		}
		s.auditAuth(r, "oidc_link", transaction.UserID, "success", "", "oidc_issuer", principal.Issuer)
		if user, err := s.store.UserByID(r.Context(), transaction.UserID); err == nil {
			s.notifySecurity(r.Context(), user, "Identity linked",
				"An identity from "+principal.Issuer+" was linked to your Uppies account. If this was not you, sign in and remove it under Profile.")
		}
		http.Redirect(w, r, profileLocation(transaction.ReturnTo, "done", "oidc"), http.StatusFound)
		return
	}
	userID, err := s.store.OIDCUser(r.Context(), principal.Issuer, principal.Subject)
	provisioned := false
	if errors.Is(err, store.ErrNotFound) {
		provisioned = true
		userID, err = s.store.CreateOIDCUser(r.Context(), email,
			principal.Issuer, principal.Subject, s.now().UnixMilli())
		if errors.Is(err, store.ErrOIDCIdentityInUse) {
			// A concurrent callback may have linked the same provider identity.
			userID, err = s.store.OIDCUser(r.Context(), principal.Issuer, principal.Subject)
		}
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// Admin SSO logins must carry a fresh IdP authentication: a
	// long-lived IdP SSO session alone is not enough to enter the
	// admin interface (AUTH-01). Viewers/editors are exempt; new
	// provisions are viewers by construction.
	user, err := s.store.UserByID(r.Context(), userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if user.Role == store.RoleAdmin {
		nowUnix := s.now().Unix()
		if principal.AuthTime <= 0 || principal.AuthTime > nowUnix+30 || nowUnix-principal.AuthTime > int64((time.Hour).Seconds()) {
			s.auditAuth(r, "oidc_login", userID, "failure", "stale_auth_time", "oidc_issuer", principal.Issuer, "acr", principal.ACR, "amr", principal.AMR)
			http.Redirect(w, r, "/admin/login?oidc=failed", http.StatusFound)
			return
		}
	}
	s.afterFirstFactor(w, r, userID, safeLocalRedirect(transaction.ReturnTo), "oidc_login", "oidc_issuer", principal.Issuer, "provisioned", provisioned, "acr", principal.ACR, "amr", principal.AMR, "auth_time", principal.AuthTime)
}

// handleOIDCUnlinkCallback completes an SSO-only unlink: the freshly
// authenticated principal must be exactly the identity being removed,
// and the browser must still hold that user's session.
func (s *Server) handleOIDCUnlinkCallback(w http.ResponseWriter, r *http.Request, transaction store.OIDCTransaction, principal identity.Identity) {
	if principal.Issuer != transaction.TargetIssuer || principal.Subject != transaction.TargetSubject {
		s.redirectOIDCFailure(w, r, transaction, "unlink_target_mismatch", principal.Issuer)
		return
	}
	sessionUserID, tokenHash, ok, err := s.sessionUser(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !ok || sessionUserID != transaction.UserID {
		s.redirectOIDCFailure(w, r, transaction, "session_mismatch", principal.Issuer)
		return
	}
	user, _ := s.store.UserByID(r.Context(), transaction.UserID)
	if err := s.store.UnlinkOIDCIdentity(r.Context(), transaction.UserID, principal.Issuer, principal.Subject, tokenHash); errors.Is(err, store.ErrNotFound) {
		s.redirectOIDCFailure(w, r, transaction, "identity_not_found", principal.Issuer)
		return
	} else if err != nil {
		s.fail(w, r, err)
		return
	}
	s.auditAuth(r, "oidc_unlink", transaction.UserID, "success", "", "oidc_issuer", principal.Issuer)
	s.notifySecurity(r.Context(), user, "Identity unlinked",
		"An identity from "+principal.Issuer+" was unlinked from your Uppies account. If this was not you, sign in and check your linked identities under Profile.")
	http.Redirect(w, r, profileLocation(transaction.ReturnTo, "done", "deleted"), http.StatusFound)
}

// handleOIDCStepUpCallback mints a single-use step-up proof after a
// fresh IdP assertion and returns the browser to the original action.
func (s *Server) handleOIDCStepUpCallback(w http.ResponseWriter, r *http.Request, transaction store.OIDCTransaction, issuer string) {
	sessionUserID, _, ok, err := s.sessionUser(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !ok || sessionUserID != transaction.UserID {
		s.redirectOIDCFailure(w, r, transaction, "session_mismatch", issuer)
		return
	}
	token := rand.Text()
	now := s.now()
	expires := now.Add(stepUpLifetime)
	if err := s.store.CreateAuthStepUp(r.Context(), transaction.UserID, hashToken(token), expires.UnixMilli(), now.UnixMilli()); err != nil {
		s.fail(w, r, err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: stepUpCookie, Value: token, Path: "/", Expires: expires,
		MaxAge: int(stepUpLifetime.Seconds()), HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: s.isHTTPS(r),
	})
	s.auditAuth(r, "oidc_stepup", transaction.UserID, "success", "", "oidc_issuer", issuer)
	http.Redirect(w, r, safeLocalRedirect(transaction.ReturnTo), http.StatusFound)
}

func (s *Server) redirectOIDCDomainFailure(w http.ResponseWriter, r *http.Request, transaction store.OIDCTransaction, issuer string) {
	event := "oidc_login"
	if transaction.UserID != 0 {
		event = "oidc_link"
	}
	s.auditAuth(r, event, transaction.UserID, "failure", "domain_not_allowed", "oidc_issuer", issuer)
	if transaction.UserID != 0 {
		http.Redirect(w, r, profileLocation(transaction.ReturnTo, "oidc", "domain"), http.StatusFound)
		return
	}
	http.Redirect(w, r, "/admin/login?oidc=domain", http.StatusFound)
}

func (s *Server) redirectOIDCFailure(w http.ResponseWriter, r *http.Request, transaction store.OIDCTransaction, reason, issuer string) {
	event := "oidc_login"
	switch transaction.Action {
	case "unlink":
		event = "oidc_unlink"
	case "stepup":
		event = "oidc_stepup"
	default:
		if transaction.UserID != 0 {
			event = "oidc_link"
		}
	}
	s.auditAuth(r, event, transaction.UserID, "failure", reason, "oidc_issuer", issuer)
	if transaction.UserID != 0 {
		http.Redirect(w, r, profileLocation(transaction.ReturnTo, "oidc", "failed"), http.StatusFound)
		return
	}
	http.Redirect(w, r, "/admin/login?oidc=failed", http.StatusFound)
}

func profileLocation(returnTo, key, value string) string {
	target := safeLocalRedirect(returnTo)
	if target == "/admin" || target == "/overview" {
		target = "/admin/profile"
	}
	u, err := url.Parse(target)
	if err != nil {
		return "/admin/profile?" + url.Values{key: {value}}.Encode()
	}
	query := u.Query()
	query.Set(key, value)
	u.RawQuery = query.Encode()
	return u.String()
}

func (s *Server) clearOIDCStateCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     oidcStateCookie,
		Value:    "",
		Path:     "/auth/oidc/callback",
		Expires:  time.Unix(1, 0),
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isHTTPS(r),
	})
}

func (s *Server) handleOIDCUnlink(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	userID, tokenHash, ok, err := s.sessionUser(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !ok {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	profile, err := s.profilePathForUserID(r.Context(), userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	passwordHash, err := s.store.PasswordHashByID(r.Context(), userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if passwordHash == store.OIDCPasswordDisabledHash {
		identities, err := s.store.OIDCIdentities(r.Context(), userID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if len(identities) <= 1 {
			s.auditAuth(r, "oidc_unlink", userID, "failure", "last_identity", "oidc_issuer", r.PostForm.Get("issuer"))
			http.Redirect(w, r, profile+"?oidc=last-login", http.StatusSeeOther)
			return
		}
	}
	issuer, subject := r.PostForm.Get("issuer"), r.PostForm.Get("subject")
	if passwordHash == store.OIDCPasswordDisabledHash {
		// SSO-only unlink: re-authenticate at the IdP first; the
		// callback unlinks only if the fresh principal is exactly
		// this identity (AUTH-06).
		s.auditAuth(r, "oidc_unlink", userID, "success", "step_up_started", "oidc_issuer", issuer)
		s.startOIDCFlowAction(w, r, userID, profile, "unlink", issuer, subject)
		return
	}
	outcome, err := s.checkStepUp(r, userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	switch outcome {
	case stepUpLimited:
		s.auditAuth(r, "oidc_unlink", userID, "throttled", "rate_limited", "oidc_issuer", issuer)
		w.Header().Set("Retry-After", "300")
		http.Redirect(w, r, profile+"?oidc=limited", http.StatusSeeOther)
		return
	case stepUpSSOOnly:
		// No local password to re-verify with; a fresh IdP assertion
		// flow for SSO-only unlink is future work, so fail closed.
		s.auditAuth(r, "oidc_unlink", userID, "failure", "step_up_unavailable", "oidc_issuer", issuer)
		http.Redirect(w, r, profile+"?oidc=password", http.StatusSeeOther)
		return
	case stepUpBad:
		s.auditAuth(r, "oidc_unlink", userID, "failure", "current_password_mismatch", "oidc_issuer", issuer)
		http.Redirect(w, r, profile+"?oidc=password", http.StatusSeeOther)
		return
	}
	unlinkUser, _ := s.store.UserByID(r.Context(), userID)
	if err := s.store.UnlinkOIDCIdentity(r.Context(), userID, issuer, subject, tokenHash); errors.Is(err, store.ErrNotFound) {
		s.auditAuth(r, "oidc_unlink", userID, "failure", "identity_not_found", "oidc_issuer", issuer)
		http.Redirect(w, r, profile, http.StatusSeeOther)
		return
	} else if err != nil {
		s.fail(w, r, err)
		return
	}
	s.auditAuth(r, "oidc_unlink", userID, "success", "", "oidc_issuer", issuer)
	s.notifySecurity(r.Context(), unlinkUser, "Identity unlinked",
		"An identity from "+issuer+" was unlinked from your Uppies account. If this was not you, sign in and check your linked identities under Profile.")
	http.Redirect(w, r, profile+"?done=deleted", http.StatusSeeOther)
}

func safeLocalRedirect(target string) string {
	if target == "" || len(target) > 2048 || strings.ContainsAny(target, "\r\n\\") {
		return "/overview"
	}
	u, err := url.ParseRequestURI(target)
	if err != nil || u.IsAbs() || u.Host != "" || u.User != nil || u.Fragment != "" ||
		!strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") ||
		strings.ContainsAny(u.Path, "\r\n\\") {
		return "/overview"
	}
	return target
}
