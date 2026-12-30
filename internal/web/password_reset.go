package web

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"uppies/internal/store"
)

const passwordResetLifetime = 30 * time.Minute

// emailChangeLifetime bounds a pending two-address email change (AUTH-14).
const emailChangeLifetime = 24 * time.Hour

func normalizePublicURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") {
		return "", errors.New("use an absolute origin URL without a path, query, or fragment")
	}
	if u.Scheme != "https" {
		host := strings.ToLower(u.Hostname())
		if u.Scheme != "http" || (host != "localhost" && host != "127.0.0.1" && host != "::1") {
			return "", errors.New("use HTTPS (HTTP is allowed only for localhost)")
		}
	}
	u.Path = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func randomPasswordResetToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

type resetPasswordPage struct {
	Chrome   chrome
	Token    string
	Problems map[string]string
	Problem  string
}

func (s *Server) handleResetPasswordForm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	s.render(w, r, http.StatusOK, "reset_password.html", resetPasswordPage{
		Chrome: s.signInChrome(r, "reset password"),
		Token:  r.URL.Query().Get("token"),
	})
}

func (s *Server) handleResetPassword(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	page := resetPasswordPage{
		Chrome: s.signInChrome(r, "reset password"),
		Token:  r.PostForm.Get("token"),
	}
	if !s.resetAttempts.allowAttempt(s.clientAddress(r), s.now()) {
		s.auditAuth(r, "password_reset", 0, "throttled", "rate_limited")
		page.Problem = "too many reset attempts. wait five minutes before trying again."
		w.Header().Set("Retry-After", "300")
		s.render(w, r, http.StatusTooManyRequests, "reset_password.html", page)
		return
	}
	password := r.PostForm.Get("password")
	confirmation := r.PostForm.Get("confirmation")
	switch {
	case len(page.Token) != 43:
		s.auditAuth(r, "password_reset", 0, "failure", "invalid_token")
		page.Problem = "this reset link is invalid or has expired. ask an administrator for a new one."
	case passwordProblem(password) != "":
		page.Problems = map[string]string{"password": passwordProblem(password)}
	case password != confirmation:
		page.Problems = map[string]string{"confirmation": "the passwords do not match."}
	default:
		tokenHash := hashToken(page.Token)
		nowMs := s.now().UnixMilli()
		valid, err := s.store.HasValidPasswordReset(r.Context(), tokenHash, nowMs)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !valid {
			s.auditAuth(r, "password_reset", 0, "failure", "invalid_token")
			page.Problem = "this reset link is invalid or has expired. ask an administrator for a new one."
			break
		}
		err = s.store.ConsumePasswordReset(r.Context(), tokenHash, hashPassword(password), nowMs)
		switch {
		case errors.Is(err, store.ErrNotFound):
			// A second request may consume the link after the check above.
			s.auditAuth(r, "password_reset", 0, "failure", "invalid_token")
			page.Problem = "this reset link is invalid or has expired. ask an administrator for a new one."
		case err != nil:
			s.fail(w, r, err)
			return
		default:
			s.auditAuth(r, "password_reset", 0, "success", "")
			http.Redirect(w, r, "/admin/login?reset=done", http.StatusSeeOther)
			return
		}
	}
	s.render(w, r, http.StatusUnprocessableEntity, "reset_password.html", page)
}

func (s *Server) handleSendPasswordReset(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	user, err := s.store.UserByID(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	actorID := int64(0)
	if account, ok := requestAccount(r); ok {
		actorID = account.user.ID
	}
	if user.Email == "" || s.mailer == nil || s.publicURL == "" {
		s.auditAuth(r, "password_reset_send", actorID, "failure", "unavailable", "target_user_id", user.ID)
		http.Redirect(w, r, "/admin/users?reset=unavailable", http.StatusSeeOther)
		return
	}
	token, err := randomPasswordResetToken()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	expires := s.now().Add(passwordResetLifetime)
	tokenHash := hashToken(token)
	if err := s.store.CreatePasswordReset(r.Context(), user.ID, tokenHash, expires.UnixMilli(), s.now().UnixMilli()); err != nil {
		s.fail(w, r, err)
		return
	}
	resetURL := s.publicURL + "/admin/reset-password?token=" + url.QueryEscape(token)
	if err := s.mailer.SendPasswordReset(r.Context(), user.Email, user.Username, resetURL, expires); err != nil {
		_ = s.store.DeletePasswordReset(r.Context(), tokenHash)
		s.log.Error("send password reset email", "user_id", user.ID, "error", err)
		s.auditAuth(r, "password_reset_send", actorID, "failure", "mail_failed", "target_user_id", user.ID)
		http.Redirect(w, r, "/admin/users?reset=failed", http.StatusSeeOther)
		return
	}
	s.auditAuth(r, "password_reset_send", actorID, "success", "", "target_user_id", user.ID)
	http.Redirect(w, r, "/admin/users?done=reset", http.StatusSeeOther)
}
