package web

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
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
	status := http.StatusSeeOther
	if r.Method == http.MethodGet {
		status = http.StatusFound
	}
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
		http.Redirect(w, r, target, status)
		return
	}
	if err := s.startSession(ctx, w, r, userID); err != nil {
		s.fail(w, r, err)
		return
	}
	s.auditAuth(r, auditEvent, userID, "success", "", auditAttrs...)
	http.Redirect(w, r, returnTo, status)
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
	EnrollAction  string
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

// --- Enrollment ---

const mfaPendingLifetime = 10 * time.Minute

// startMFAEnrollment mints a pending secret for a user. It is only
// ever shown to a user who just re-verified (profile step-up) or just
// passed the first factor (mandatory pre-session enrollment).
func (s *Server) startMFAEnrollment(r *http.Request, userID int64) ([]byte, error) {
	secret, err := newTOTPSecret()
	if err != nil {
		return nil, err
	}
	enc, err := encryptTOTPSecret(s.mfaKey, userID, secret)
	if err != nil {
		return nil, err
	}
	expires := s.now().Add(mfaPendingLifetime)
	if err := s.store.SetMFAPending(r.Context(), userID, enc, expires.UnixMilli()); err != nil {
		return nil, err
	}
	s.auditAuth(r, "mfa_enrollment_started", userID, "success", "")
	return secret, nil
}

// confirmMFAEnrollment verifies a code against the pending secret,
// activates it, and mints replacement recovery codes (returned for
// one-time display). The confirming step is consumed so it cannot
// be replayed as a login code.
func (s *Server) confirmMFAEnrollment(r *http.Request, userID int64, presented string) ([]string, bool) {
	if s.mfaKey == nil {
		return nil, false
	}
	ctx := r.Context()
	state, err := s.store.MFAState(ctx, userID)
	if err != nil || state.PendingSecretEnc == "" || state.PendingExpiresAtMs <= s.now().UnixMilli() {
		return nil, false
	}
	secret, err := decryptTOTPSecret(s.mfaKey, userID, state.PendingSecretEnc)
	if err != nil {
		return nil, false
	}
	step, ok := matchTOTPStep(secret, s.now().Unix(), presented)
	if !ok {
		return nil, false
	}
	if err := s.store.ConfirmMFA(ctx, userID, step, s.now().UnixMilli()); err != nil {
		return nil, false
	}
	codes := generateRecoveryCodes()
	hashes := make([]string, len(codes))
	for i, code := range codes {
		hashes[i] = hashToken(normalizeRecoveryCode(code))
	}
	if err := s.store.ReplaceRecoveryCodes(ctx, userID, hashes, s.now().UnixMilli()); err != nil {
		return nil, false
	}
	s.auditAuth(r, "mfa_enrolled", userID, "success", "")
	return codes, true
}

// generateRecoveryCodes mints one-time recovery codes for display.
// The store keeps only hashes of the normalized form.
func generateRecoveryCodes() []string {
	codes := make([]string, recoveryCodeCount)
	for i := range codes {
		raw := make([]byte, recoveryCodeBytes)
		if _, err := rand.Read(raw); err != nil {
			panic(err) // crypto/rand.Read never returns an error
		}
		encoded := totpSecretBase32(raw) // 32 chars
		var groups []string
		for j := 0; j+4 <= len(encoded); j += 4 {
			groups = append(groups, encoded[j:j+4])
		}
		codes[i] = strings.Join(groups, "-")
	}
	return codes
}

func (s *Server) mfaEnrollPageForSecret(r *http.Request, userID int64, secret []byte, action string) mfaPage {
	user, _ := s.store.UserByID(r.Context(), userID)
	label := user.Username
	return mfaPage{
		SecretBase32: totpSecretBase32(secret),
		OtpauthURL: "otpauth://totp/Uppies:" + url.PathEscape(label) +
			"?secret=" + totpSecretBase32(secret) + "&issuer=Uppies&algorithm=SHA1&digits=6&period=30",
		EnrollAction: action,
	}
}

// recoveryCodePage renders freshly minted codes exactly once.
func (s *Server) renderMFACodes(w http.ResponseWriter, r *http.Request, chrome chrome, codes []string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	s.render(w, r, http.StatusOK, "mfa_enroll.html", mfaPage{
		Chrome: chrome, RecoveryCodes: codes, JustEnrolled: true,
	})
}

func (s *Server) renderMFAEnroll(w http.ResponseWriter, r *http.Request, status int, page mfaPage) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	s.render(w, r, status, "mfa_enroll.html", page)
}

// handleMFAEnrollPage shows the signed-in enrollment start form.
func (s *Server) handleMFAEnrollPage(w http.ResponseWriter, r *http.Request) {
	userID, _, ok, err := s.sessionUser(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !ok {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	page := mfaPage{Chrome: s.adminChrome(r, "two-factor authentication")}
	if s.mfaKey == nil {
		page.Problem = "two-factor authentication is not configured on this install (UPPIES_MFA_ENCRYPTION_KEY is unset)."
	} else {
		page.EnrollAction = r.URL.Path
		page.Enrolled = false
		if state, err := s.store.MFAState(r.Context(), userID); err == nil {
			page.Enrolled = state.Enrolled()
		}
	}
	s.renderMFAEnroll(w, r, http.StatusOK, page)
}

// handleMFAEnroll handles both signed-in enrollment phases: a POST
// with "current" starts enrollment (step-up verified first, secret
// shown once), a POST with "code" confirms it.
func (s *Server) handleMFAEnroll(w http.ResponseWriter, r *http.Request) {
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
	chrome := s.adminChrome(r, "two-factor authentication")
	if s.mfaKey == nil {
		s.renderMFAEnroll(w, r, http.StatusServiceUnavailable, mfaPage{
			Chrome:  chrome,
			Problem: "two-factor authentication is not configured on this install (UPPIES_MFA_ENCRYPTION_KEY is unset).",
		})
		return
	}
	if code := r.PostForm.Get("code"); code != "" {
		codes, confirmed := s.confirmMFAEnrollment(r, userID, code)
		if !confirmed {
			page := mfaPage{Chrome: chrome, EnrollAction: r.URL.Path,
				Problem: "that code is not right. if the pending setup expired, start again."}
			s.renderMFAEnroll(w, r, http.StatusUnprocessableEntity, page)
			return
		}
		s.renderMFACodes(w, r, chrome, codes)
		return
	}
	outcome, err := s.checkStepUp(r, userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	switch outcome {
	case stepUpOK:
	default:
		problem := "confirm your current password to start enrollment."
		status := http.StatusUnprocessableEntity
		if outcome == stepUpLimited {
			w.Header().Set("Retry-After", "300")
			status = http.StatusTooManyRequests
			problem = "too many failed attempts. wait five minutes and try again."
		} else if outcome == stepUpSSOOnly {
			problem = "this account has no local password to confirm with."
		}
		s.renderMFAEnroll(w, r, status, mfaPage{Chrome: chrome, EnrollAction: r.URL.Path, Problem: problem})
		return
	}
	secret, err := s.startMFAEnrollment(r, userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	page := s.mfaEnrollPageForSecret(r, userID, secret, r.URL.Path)
	page.Chrome = chrome
	s.renderMFAEnroll(w, r, http.StatusOK, page)
}

// handleMFADisable turns MFA off after step-up password plus a valid
// TOTP/recovery code, revoking the user's other sessions.
func (s *Server) handleMFADisable(w http.ResponseWriter, r *http.Request) {
	userID, tokenHash, ok, err := s.sessionUser(r)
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
	outcome, err := s.checkStepUp(r, userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	switch outcome {
	case stepUpOK:
	default:
		s.renderProfileProblems(w, r, map[string]string{"mfa": "confirm your current password to disable two-factor authentication."})
		return
	}
	if !s.verifyMFAForUser(r.Context(), w, r, userID, r.PostForm.Get("code"), s.now().UnixMilli()) {
		s.renderProfileProblems(w, r, map[string]string{"mfa": "that code is not right."})
		return
	}
	if err := s.store.DisableMFA(r.Context(), userID); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.RevokeOtherSessions(r.Context(), userID, tokenHash); err != nil {
		s.fail(w, r, err)
		return
	}
	s.auditAuth(r, "mfa_disabled", userID, "success", "")
	if user, err := s.store.UserByID(r.Context(), userID); err == nil {
		s.notifySecurity(r.Context(), user, "Two-factor authentication disabled",
			"Two-factor authentication was disabled on your Uppies account. If this was not you, re-enable it under Profile immediately.")
	}
	profile, err := s.profilePathForUserID(r.Context(), userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, profile+"?done=mfa-disabled", http.StatusSeeOther)
}

// handleMFARecovery regenerates recovery codes after step-up and
// shows the new set exactly once.
func (s *Server) handleMFARecovery(w http.ResponseWriter, r *http.Request) {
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
	outcome, err := s.checkStepUp(r, userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if outcome != stepUpOK {
		s.renderProfileProblems(w, r, map[string]string{"mfa": "confirm your current password to regenerate recovery codes."})
		return
	}
	codes := generateRecoveryCodes()
	hashes := make([]string, len(codes))
	for i, code := range codes {
		hashes[i] = hashToken(normalizeRecoveryCode(code))
	}
	if err := s.store.ReplaceRecoveryCodes(r.Context(), userID, hashes, s.now().UnixMilli()); err != nil {
		s.fail(w, r, err)
		return
	}
	s.auditAuth(r, "mfa_recovery_regenerated", userID, "success", "")
	s.renderMFACodes(w, r, s.adminChrome(r, "two-factor authentication"), codes)
}

// --- Pre-session (mandatory admin) enrollment ---

func (s *Server) handleMFAEnrollChallengeForm(w http.ResponseWriter, r *http.Request) {
	challenge, _, ok := s.mfaChallengeFromRequest(r)
	if !ok {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	userID := challenge.UserID
	state, err := s.store.MFAState(r.Context(), userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if state.Enrolled() {
		http.Redirect(w, r, mfaChallengePath, http.StatusSeeOther)
		return
	}
	if s.mfaKey == nil {
		s.renderMFAEnroll(w, r, http.StatusServiceUnavailable, mfaPage{
			Chrome:  s.signInChrome(r, "set up two-factor authentication"),
			Problem: "two-factor authentication is not configured on this install.",
		})
		return
	}
	var secret []byte
	if state.PendingSecretEnc != "" && state.PendingExpiresAtMs > s.now().UnixMilli() {
		secret, err = decryptTOTPSecret(s.mfaKey, userID, state.PendingSecretEnc)
	}
	if secret == nil {
		secret, err = s.startMFAEnrollment(r, userID)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	page := s.mfaEnrollPageForSecret(r, userID, secret, mfaEnrollPath)
	page.Chrome = s.signInChrome(r, "set up two-factor authentication")
	s.renderMFAEnroll(w, r, http.StatusOK, page)
}

func (s *Server) handleMFAEnrollChallenge(w http.ResponseWriter, r *http.Request) {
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
	codes, confirmed := s.confirmMFAEnrollment(r, userID, r.PostForm.Get("code"))
	if !confirmed {
		_ = s.store.RecordMFAChallengeFailure(r.Context(), tokenHash, maxMFAAttempts)
		page := mfaPage{
			Chrome:       s.signInChrome(r, "set up two-factor authentication"),
			Problem:      "that code is not right. try again.",
			EnrollAction: mfaEnrollPath,
		}
		// Re-show the pending secret so the user can retry with the
		// same enrollment rather than starting over blind.
		if state, err := s.store.MFAState(r.Context(), userID); err == nil && state.PendingSecretEnc != "" && s.mfaKey != nil {
			if secret, err := decryptTOTPSecret(s.mfaKey, userID, state.PendingSecretEnc); err == nil {
				page.SecretBase32 = totpSecretBase32(secret)
				page.OtpauthURL = "otpauth://totp/Uppies:?secret=" + page.SecretBase32 + "&issuer=Uppies&algorithm=SHA1&digits=6&period=30"
			}
		}
		s.renderMFAEnroll(w, r, http.StatusUnprocessableEntity, page)
		return
	}
	_ = s.store.DeleteMFAChallenge(r.Context(), tokenHash)
	s.clearMFAPendingCookie(w, r)
	if err := s.startSession(r.Context(), w, r, userID); err != nil {
		s.fail(w, r, err)
		return
	}
	s.auditAuth(r, "login", userID, "success", "", "via", "mfa_enrollment")
	s.renderMFACodes(w, r, s.signInChrome(r, "two-factor authentication"), codes)
}
