package web

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"strings"
	"time"

	"uppies/internal/store"
)

const (
	mfaPendingCookie     = "uppies_mfa_pending"
	mfaChallengeLifetime = 5 * time.Minute
	maxMFAAttempts       = 5
	mfaChallengePath     = "/admin/login/mfa"
	mfaEnrollPath        = "/admin/login/mfa/enroll"
	recoveryCodeBytes    = 20
	recoveryCodeCount    = 10
)

// afterFirstFactor completes sign-in after the first factor (password
// or OIDC) succeeds. Enrolled accounts (and, when a key is configured,
// not-yet-enrolled admins) are diverted to a TOTP challenge backed by
// a separate pending-login cookie — never a session — while everyone
// else gets a normal session. SSO-only accounts are exempt: they have
// no local password to enroll with and rely on their IdP's assurance.
// auditEvent/auditAttrs describe the eventual full-sign-in audit line.
func (s *Server) afterFirstFactor(w http.ResponseWriter, r *http.Request, userID int64, returnTo, auditEvent string, auditAttrs ...any) {
	ctx := r.Context()
	state, err := s.store.MFAState(ctx, userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	user, err := s.store.UserByID(ctx, userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	passwordHash, err := s.store.PasswordHashByID(ctx, userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ssoOnly := passwordHash == store.OIDCPasswordDisabledHash
	enrolled := state.Enrolled() && !ssoOnly
	mandatoryEnroll := !enrolled && !ssoOnly && user.Role == store.RoleAdmin && s.mfaKey != nil
	if enrolled || mandatoryEnroll {
		if s.mfaKey == nil {
			// Fail closed: an enrolled account must never degrade to
			// password-only because the operator dropped the key.
			s.log.Error("MFA required but encryption key is not configured", "user_id", userID)
			s.auditAuth(r, auditEvent, userID, "failure", "mfa_unavailable", auditAttrs...)
			s.render(w, r, http.StatusServiceUnavailable, "login.html", credentialsPage{
				Chrome: s.signInChrome(r, "sign in"), OIDCEnabled: s.oidc != nil,
				Problem: "sign-in is temporarily unavailable. try again later.",
			})
			return
		}
		target := mfaChallengePath
		purpose := "verify"
		if mandatoryEnroll {
			target = mfaEnrollPath
			purpose = "enroll"
		}
		if !s.issueMFAChallenge(w, r, userID) {
			return
		}
		s.auditAuth(r, "mfa_challenge_issued", userID, "success", "", "purpose", purpose)
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	if err := s.startSession(ctx, w, r, userID); err != nil {
		s.fail(w, r, err)
		return
	}
	s.auditAuth(r, auditEvent, userID, "success", "", auditAttrs...)
	http.Redirect(w, r, returnTo, http.StatusSeeOther)
}

// issueMFAChallenge mints a pending-login challenge and sets its cookie.
func (s *Server) issueMFAChallenge(w http.ResponseWriter, r *http.Request, userID int64) bool {
	token := rand.Text()
	now := s.now()
	expires := now.Add(mfaChallengeLifetime)
	if err := s.store.CreateMFAChallenge(r.Context(), userID, hashToken(token), expires.UnixMilli(), now.UnixMilli()); err != nil {
		s.fail(w, r, err)
		return false
	}
	http.SetCookie(w, &http.Cookie{
		Name:     mfaPendingCookie,
		Value:    token,
		Path:     "/admin/login",
		Expires:  expires,
		MaxAge:   int(mfaChallengeLifetime.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isHTTPS(r),
	})
	return true
}

func (s *Server) clearMFAPendingCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     mfaPendingCookie,
		Path:     "/admin/login",
		Expires:  time.Unix(1, 0),
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isHTTPS(r),
	})
}

// mfaChallengeFromRequest resolves the pending-login cookie to its
// challenge row. ok is false when there is no live challenge.
func (s *Server) mfaChallengeFromRequest(r *http.Request) (store.MFAChallenge, string, bool) {
	cookie, err := r.Cookie(mfaPendingCookie)
	if err != nil || cookie.Value == "" {
		return store.MFAChallenge{}, "", false
	}
	tokenHash := hashToken(cookie.Value)
	challenge, err := s.store.MFAChallengeByHash(r.Context(), tokenHash, s.now().UnixMilli())
	if err != nil {
		return store.MFAChallenge{}, "", false
	}
	return challenge, tokenHash, true
}

type mfaPage struct {
	Chrome  chrome
	Problem string
	// Enrollment rendering (mfa_enroll.html).
	SecretBase32  string
	OtpauthURL    string
	RecoveryCodes []string
	JustEnrolled  bool
	Enrolled      bool
}

func (s *Server) handleMFAChallengeForm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if _, _, ok := s.mfaChallengeFromRequest(r); !ok {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	s.render(w, r, http.StatusOK, "mfa_challenge.html", mfaPage{Chrome: s.signInChrome(r, "two-factor sign-in")})
}

func (s *Server) handleMFAChallenge(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	challenge, tokenHash, ok := s.mfaChallengeFromRequest(r)
	if !ok {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	userID := challenge.UserID
	nowMs := s.now().UnixMilli()
	if s.verifyMFAForUser(r.Context(), w, r, userID, r.PostForm.Get("code"), nowMs) {
		s.auditAuth(r, "mfa_verify", userID, "success", "")
		_ = s.store.DeleteMFAChallenge(r.Context(), tokenHash)
		s.clearMFAPendingCookie(w, r)
		if err := s.startSession(r.Context(), w, r, userID); err != nil {
			s.fail(w, r, err)
			return
		}
		http.Redirect(w, r, "/overview", http.StatusSeeOther)
		return
	}
	s.auditAuth(r, "mfa_verify", userID, "failure", "bad_code")
	if err := s.store.RecordMFAChallengeFailure(r.Context(), tokenHash, maxMFAAttempts); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, err)
		return
	}
	if _, _, ok := s.mfaChallengeFromRequest(r); !ok {
		// Attempts exhausted (or expired): restart sign-in cleanly.
		s.clearMFAPendingCookie(w, r)
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	s.render(w, r, http.StatusUnprocessableEntity, "mfa_challenge.html", mfaPage{
		Chrome:  s.signInChrome(r, "two-factor sign-in"),
		Problem: "that code is not right. try again.",
	})
}

// verifyMFAForUser checks a presented TOTP code (with replay guard) or
// a recovery code for one user. It writes nothing on failure.
func (s *Server) verifyMFAForUser(ctx context.Context, w http.ResponseWriter, r *http.Request, userID int64, presented string, nowMs int64) bool {
	state, err := s.store.MFAState(ctx, userID)
	if err != nil || !state.Enrolled() {
		return false
	}
	if s.mfaKey == nil {
		s.log.Error("MFA verification attempted without encryption key", "user_id", userID)
		return false
	}
	secret, err := decryptTOTPSecret(s.mfaKey, userID, state.SecretEnc)
	if err != nil {
		s.log.Error("decrypt MFA secret", "user_id", userID, "error", err)
		return false
	}
	if step, ok := matchTOTPStep(secret, nowMs/1000, presented); ok {
		consumed, err := s.store.ConsumeMFAStep(ctx, userID, step)
		return err == nil && consumed
	}
	codeHash := hashToken(normalizeRecoveryCode(presented))
	consumed, err := s.store.ConsumeRecoveryCode(ctx, userID, codeHash, nowMs)
	return err == nil && consumed
}

// normalizeRecoveryCode canonicalizes a pasted recovery code for hashing.
func normalizeRecoveryCode(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	code = strings.ReplaceAll(code, "-", "")
	code = strings.ReplaceAll(code, " ", "")
	return code
}
