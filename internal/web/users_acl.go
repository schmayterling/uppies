package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"uppies/internal/alert"
	"uppies/internal/store"
)

func rolePrefix(role string) string {
	switch role {
	case store.RoleEditor:
		return "/editor"
	case store.RoleViewer:
		return "/viewer"
	default:
		return "/admin"
	}
}

func profilePath(role string) string {
	return rolePrefix(role) + "/profile"
}

func (s *Server) profilePathForUserID(ctx context.Context, userID int64) (string, error) {
	user, err := s.store.UserByID(ctx, userID)
	if err != nil {
		return "", err
	}
	return profilePath(user.Role), nil
}

type usersPage struct {
	Chrome        chrome
	Users         []store.User
	Roles         []string
	Me            int64
	FormMode      string
	FormID        int64
	FormUsername  string
	FormEmail     string
	FormRole      string
	Problems      map[string]string
	Notice        string
	Problem       string
	CanEmailReset bool
}

func (s *Server) usersPage(r *http.Request) (usersPage, error) {
	page := usersPage{
		Chrome:        s.adminChrome(r, "users"),
		Roles:         store.UserRoles(),
		CanEmailReset: s.mailer != nil && s.publicURL != "",
	}
	me, _, ok, err := s.sessionUser(r)
	if err != nil {
		return page, err
	}
	if !ok {
		return page, store.ErrNotFound
	}
	page.Me = me
	users, err := s.store.Users(r.Context())
	if err != nil {
		return page, err
	}
	page.Users = users
	switch r.URL.Query().Get("done") {
	case "added":
		page.Notice = "the account was added."
	case "updated":
		page.Notice = "the account was updated."
	case "password":
		page.Notice = "the password was changed and the other sessions were signed out."
	case "reset":
		page.Notice = "a one-time password reset link was emailed."
	case "removed":
		page.Notice = "the account was removed."
	}
	switch r.URL.Query().Get("reset") {
	case "unavailable":
		page.Problem = "add an email address and configure SMTP plus UPPIES_PUBLIC_URL before sending a reset link."
	case "failed":
		page.Problem = "the reset email could not be sent. check the SMTP configuration and try again."
	}
	return page, nil
}

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	page, err := s.usersPage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "users.html", page)
}

func (s *Server) renderUsersProblem(w http.ResponseWriter, r *http.Request, mode string, id int64, username, email, role string, problems map[string]string) {
	page, err := s.usersPage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	page.FormMode, page.FormID = mode, id
	page.FormUsername, page.FormEmail, page.FormRole = username, email, role
	page.Problems = problems
	s.render(w, r, http.StatusUnprocessableEntity, "users.html", page)
}

func userFieldsProblems(username, email string) map[string]string {
	problems := make(map[string]string)
	if username == "" || utf8.RuneCountInString(username) > 64 {
		problems["username"] = "choose a username of 1 to 64 characters."
	}
	if utf8.RuneCountInString(email) > 320 || (email != "" && alert.ValidateEmail(email) != nil) {
		problems["email"] = "enter a valid email address, or leave it blank."
	}
	return problems
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	username := strings.TrimSpace(r.PostForm.Get("username"))
	email := strings.TrimSpace(r.PostForm.Get("email"))
	role := r.PostForm.Get("role")
	if role == "" {
		role = store.RoleEditor
	}
	password := r.PostForm.Get("password")
	problems := userFieldsProblems(username, email)
	if !store.ValidUserRole(role) {
		problems["role"] = "choose admin, editor, or viewer."
	}
	if problem := passwordProblem(password); problem != "" {
		problems["password"] = problem
	}
	if len(problems) == 0 {
		err := s.store.CreateUserWithRole(r.Context(), username, email, role, hashPassword(password), s.now().UnixMilli())
		if errors.Is(err, store.ErrUsernameTaken) {
			problems["username"] = "another account already has this username."
		} else if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if len(problems) != 0 {
		s.renderUsersProblem(w, r, "create", 0, username, email, role, problems)
		return
	}
	actorID := int64(0)
	if account, ok := requestAccount(r); ok {
		actorID = account.user.ID
	}
	s.auditAuth(r, "user_created", actorID, "success", "", "username", username, "role", role)
	http.Redirect(w, r, "/admin/users?done=added", http.StatusSeeOther)
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	me, _, ok, err := s.sessionUser(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !ok {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	username := strings.TrimSpace(r.PostForm.Get("username"))
	email := strings.TrimSpace(r.PostForm.Get("email"))
	role := r.PostForm.Get("role")
	problems := userFieldsProblems(username, email)
	if !store.ValidUserRole(role) {
		problems["role"] = "choose admin, editor, or viewer."
	}
	previousUser, _ := s.store.UserByID(r.Context(), id)
	// Two-address verified email change (AUTH-14): when mail is
	// configured, a new address only becomes live after its owner
	// confirms via the emailed link; the old address is notified of
	// the request. Without mail configuration there is no reset
	// destination to verify against, so the historical direct set
	// applies (the address cannot receive resets anyway).
	pendingEmail := email != "" && email != previousUser.Email && s.mailer != nil && s.publicURL != ""
	applyEmail := email
	if pendingEmail {
		applyEmail = previousUser.Email
	}
	if len(problems) == 0 {
		err := s.store.UpdateUser(r.Context(), id, username, applyEmail, role)
		if errors.Is(err, store.ErrUsernameTaken) {
			problems["username"] = "another account already has this username."
		} else if errors.Is(err, store.ErrLastAdmin) {
			problems["role"] = "the last administrator cannot be demoted."
		} else if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if len(problems) != 0 {
		s.renderUsersProblem(w, r, "edit", id, username, email, role, problems)
		return
	}
	if pendingEmail {
		rawToken, err := randomPasswordResetToken()
		if err != nil {
			s.fail(w, r, err)
			return
		}
		expires := s.now().Add(emailChangeLifetime)
		if err := s.store.SetPendingEmail(r.Context(), id, email, hashToken(rawToken), expires.UnixMilli()); err != nil {
			s.fail(w, r, err)
			return
		}
		confirmURL := s.publicURL + "/admin/email-change/confirm?token=" + url.QueryEscape(rawToken)
		confirmBody := "An Uppies administrator requested this email address for the account " + previousUser.Username +
			". Confirm the change within 24 hours:\n" + confirmURL +
			"\nIf you did not expect this, you can ignore this message; the address will not change."
		if err := s.mailer.SendSecurityNotice(r.Context(), email, previousUser.Username, "Confirm your new Uppies email address", confirmBody); err != nil {
			_ = s.store.ClearPendingEmail(r.Context(), id)
			s.log.Error("send email-change confirmation", "user_id", id, "error", err)
			s.renderUsersProblem(w, r, "edit", id, username, email, role,
				map[string]string{"email": "the confirmation email could not be sent. check the SMTP configuration and try again."})
			return
		}
		s.auditAuth(r, "email_change_requested", me, "success", "", "target_user_id", id)
		if previousUser.Email != "" {
			s.notifySecurity(r.Context(), previousUser, "Email change requested",
				"An Uppies administrator requested changing the email address on your account to "+email+". The change takes effect only after the new address confirms it. If this was not you, contact your administrator immediately.")
		}
	} else if previousUser.Email != "" && previousUser.Email != email {
		// Direct-set path (no mail configured): still notify the previous
		// address when one exists.
		s.notifySecurity(r.Context(), previousUser, "Email address changed",
			"An Uppies administrator changed the email address on your account to "+email+". If this was not you, contact your administrator immediately.")
	}
	s.auditAuth(r, "user_updated", me, "success", "", "target_user_id", id, "username", username, "role", role)
	if id == me && role != store.RoleAdmin {
		http.Redirect(w, r, profilePath(role)+"?done=profile", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/admin/users?done=updated", http.StatusSeeOther)
}

// handleConfirmEmailChange applies a pending email change whose
// emailed token is presented. The token is the credential (single-use,
// 24h); invalid or expired links fail generically to the login page.
func (s *Server) handleConfirmEmailChange(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	token := r.URL.Query().Get("token")
	userID, previousEmail, err := s.store.ConfirmPendingEmail(r.Context(), hashToken(token), s.now().UnixMilli())
	if err != nil {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	user, err := s.store.UserByID(r.Context(), userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.auditAuth(r, "email_change_confirmed", userID, "success", "", "target_user_id", userID)
	oldUser := user
	oldUser.Email = previousEmail
	if previousEmail != "" {
		s.notifySecurity(r.Context(), oldUser, "Email address changed",
			"The email address on your Uppies account was changed after confirmation at the new address. If this was not you, contact your administrator immediately.")
	}
	s.notifySecurity(r.Context(), user, "Email confirmed",
		"This email address is now the contact address for your Uppies account.")
	http.Redirect(w, r, "/admin/login?email=done", http.StatusSeeOther)
}

func (s *Server) handleAdminSetPassword(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	password, confirmation := r.PostForm.Get("password"), r.PostForm.Get("confirmation")
	problems := make(map[string]string)
	if problem := passwordProblem(password); problem != "" {
		problems["password"] = problem
	}
	if password != confirmation {
		problems["confirmation"] = "the passwords do not match."
	}
	if len(problems) != 0 {
		s.renderUsersProblem(w, r, "password", id, "", "", "", problems)
		return
	}
	me, _, signedIn, err := s.sessionUser(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !signedIn {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	outcome, err := s.checkStepUp(r, me)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	switch outcome {
	case stepUpLimited:
		w.Header().Set("Retry-After", "300")
		problems["current"] = "too many failed attempts. wait five minutes and try again."
	case stepUpSSOOnly:
		// SSO-only admin: fresh IdP assertion first, then resubmit.
		s.startOIDCFlowAction(w, r, me, "/admin/users", "stepup", "", "")
		return
	case stepUpBad:
		problems["current"] = "confirm your current password."
	}
	if len(problems) != 0 {
		s.renderUsersProblem(w, r, "password", id, "", "", "", problems)
		return
	}
	targetUser, _ := s.store.UserByID(r.Context(), id)
	if err := s.store.SetUserPassword(r.Context(), id, hashPassword(password)); err != nil {
		s.fail(w, r, err)
		return
	}
	s.notifySecurity(r.Context(), targetUser, "Password changed",
		"An Uppies administrator changed your password and signed out all of your sessions. If this was not expected, contact your administrator.")
	actorID := int64(0)
	if account, ok := requestAccount(r); ok {
		actorID = account.user.ID
	}
	s.auditAuth(r, "password_change", actorID, "success", "", "target_user_id", id)
	http.Redirect(w, r, "/admin/users?done=password", http.StatusSeeOther)
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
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
	if r.PostForm.Get("confirmation") != user.Username {
		s.renderUsersProblem(w, r, "delete", id, "", "", "", map[string]string{
			"delete": "type the account's exact username to confirm deletion.",
		})
		return
	}
	me, _, _, err := s.sessionUser(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.DeleteUser(r.Context(), id); errors.Is(err, store.ErrLastUser) {
		s.renderUsersProblem(w, r, "delete", id, "", "", "", map[string]string{
			"delete": "the last account cannot be removed.",
		})
		return
	} else if errors.Is(err, store.ErrLastAdmin) {
		s.renderUsersProblem(w, r, "delete", id, "", "", "", map[string]string{
			"delete": "the last administrator cannot be removed.",
		})
		return
	} else if err != nil {
		s.fail(w, r, err)
		return
	}
	actorID := int64(0)
	if account, ok := requestAccount(r); ok {
		actorID = account.user.ID
	}
	s.auditAuth(r, "user_deleted", actorID, "success", "", "target_user_id", id, "username", user.Username)
	if id == me {
		s.expireSessionCookie(w, r)
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/admin/users?done=removed", http.StatusSeeOther)
}

type profilePage struct {
	Chrome           chrome
	User             store.User
	Sessions         []store.SessionInfo
	CurrentTokenHash string
	MFAEnrolled      bool
	MFAKeyConfigured bool
	OIDCEnabled      bool
	OIDCIdentities   []store.OIDCIdentity
	PasswordDisabled bool
	Problems         map[string]string
	Notice           string
	OIDCProblem      string
}

func (s *Server) profilePage(r *http.Request) (profilePage, error) {
	account, ok := requestAccount(r)
	if !ok {
		return profilePage{}, store.ErrNotFound
	}
	userID := account.user.ID
	page := profilePage{Chrome: s.adminChrome(r, "profile"), OIDCEnabled: s.oidc != nil}
	page.User = account.user
	passwordHash, err := s.store.PasswordHashByID(r.Context(), userID)
	if err != nil {
		return page, err
	}
	page.PasswordDisabled = passwordHash == store.OIDCPasswordDisabledHash
	page.CurrentTokenHash = account.tokenHash
	page.Sessions, err = s.store.UserSessions(r.Context(), userID, s.now().UnixMilli())
	if err != nil {
		return page, err
	}
	page.MFAKeyConfigured = s.mfaKey != nil
	if state, err := s.store.MFAState(r.Context(), userID); err == nil {
		page.MFAEnrolled = state.Enrolled()
	}
	if page.OIDCEnabled {
		page.OIDCIdentities, err = s.store.OIDCIdentities(r.Context(), userID)
		if err != nil {
			return page, err
		}
	}
	switch r.URL.Query().Get("done") {
	case "profile":
		page.Notice = "your profile was updated."
	case "password":
		page.Notice = "your password was changed. other sessions were signed out."
	case "oidc":
		page.Notice = "the identity was linked."
	case "deleted":
		page.Notice = "your identity was unlinked."
	case "removed":
		page.Notice = "your account was removed."
	case "mfa-disabled":
		page.Notice = "two-factor authentication was disabled. other sessions were signed out."
	case "session-revoked":
		page.Notice = "that session was signed out."
	case "sessions-revoked":
		page.Notice = "your other sessions were signed out."
	}
	switch r.URL.Query().Get("oidc") {
	case "failed":
		page.OIDCProblem = "the identity could not be linked. it may already be linked to another account."
	case "domain":
		page.OIDCProblem = "SSO requires a configured allowed email domain and a verified address at that domain."
	case "last-login":
		page.OIDCProblem = "this SSO-only account must keep its identity linked to retain access."
	case "password":
		page.OIDCProblem = "enter your current Uppies password to confirm this change."
	case "limited":
		page.OIDCProblem = "too many password checks. wait five minutes before trying again."
	}
	return page, nil
}

func (s *Server) handleProfile(w http.ResponseWriter, r *http.Request) {
	page, err := s.profilePage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if r.URL.Path == "/admin/profile" && page.User.Role != store.RoleAdmin {
		location := page.Chrome.ProfilePath
		if r.URL.RawQuery != "" {
			location += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, location, http.StatusFound)
		return
	}
	s.render(w, r, http.StatusOK, "profile.html", page)
}

func (s *Server) renderProfileProblems(w http.ResponseWriter, r *http.Request, problems map[string]string) {
	page, err := s.profilePage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	page.Problems = problems
	s.render(w, r, http.StatusUnprocessableEntity, "profile.html", page)
}

func (s *Server) handleUpdateProfile(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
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
	username := strings.TrimSpace(r.PostForm.Get("username"))
	problems := userFieldsProblems(username, "")
	if len(problems) != 0 {
		s.renderProfileProblems(w, r, problems)
		return
	}
	if err := s.store.UpdateUserProfile(r.Context(), userID, username); errors.Is(err, store.ErrUsernameTaken) {
		s.renderProfileProblems(w, r, map[string]string{"username": "another account already has this username."})
		return
	} else if err != nil {
		s.fail(w, r, err)
		return
	}
	profile, err := s.profilePathForUserID(r.Context(), userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.auditAuth(r, "user_updated", userID, "success", "", "target_user_id", userID, "username", username)
	http.Redirect(w, r, profile+"?done=profile", http.StatusSeeOther)
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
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
	client := s.clientAddress(r)
	account := userKey(userID)
	now := s.now()
	acctBlocked, acctErr := s.accountBlocked(r.Context(), account, now)
	if acctErr != nil {
		s.fail(w, r, acctErr)
		return
	}
	if s.loginAttempts.blocked(client, now) || acctBlocked {
		w.Header().Set("Retry-After", "300")
		s.renderProfileProblems(w, r, map[string]string{
			"current": "too many failed attempts. wait five minutes and try again.",
		})
		return
	}
	hash, err := s.store.PasswordHashByID(r.Context(), userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	problems := make(map[string]string)
	switch {
	case hash == store.OIDCPasswordDisabledHash:
		s.auditAuth(r, "password_change", userID, "failure", "password_disabled")
		problems["current"] = "this SSO-only account has no local password."
	default:
		matches, err := verifyRequestPassword(r.Context(), hash, r.PostForm.Get("current"))
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !matches {
			s.auditAuth(r, "password_change", userID, "failure", "current_password_mismatch")
			s.loginAttempts.recordAttempt(client, now)
			if err := s.recordAccountFailure(r.Context(), account, now); err != nil {
				s.fail(w, r, err)
				return
			}
			problems["current"] = "that is not your current password."
		}
	}
	password, confirmation := r.PostForm.Get("new"), r.PostForm.Get("confirmation")
	if problem := passwordProblem(password); problem != "" {
		problems["new"] = problem
	}
	if password != confirmation {
		problems["confirmation"] = "the passwords do not match."
	}
	if len(problems) != 0 {
		s.renderProfileProblems(w, r, problems)
		return
	}
	changedUser, _ := s.store.UserByID(r.Context(), userID)
	if err := s.store.SetPassword(r.Context(), userID, hashPassword(password), tokenHash); err != nil {
		s.fail(w, r, err)
		return
	}
	s.auditAuth(r, "password_change", userID, "success", "")
	s.notifySecurity(r.Context(), changedUser, "Password changed",
		"Your Uppies password was changed. Other sessions were signed out. If this was not you, reset your password immediately.")
	profile, err := s.profilePathForUserID(r.Context(), userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, profile+"?done=password", http.StatusSeeOther)
}

func (s *Server) handleDeleteOwnUser(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	account, ok := requestAccount(r)
	if !ok {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	userID := account.user.ID
	if r.PostForm.Get("confirmation") != account.user.Username {
		s.renderProfileProblems(w, r, map[string]string{"delete": "type your exact username to confirm deletion."})
		return
	}
	if err := s.store.DeleteUser(r.Context(), userID); errors.Is(err, store.ErrLastUser) {
		s.renderProfileProblems(w, r, map[string]string{"delete": "the last account cannot be removed."})
		return
	} else if errors.Is(err, store.ErrLastAdmin) {
		s.renderProfileProblems(w, r, map[string]string{"delete": "the last administrator cannot be removed."})
		return
	} else if err != nil {
		s.fail(w, r, err)
		return
	}
	s.auditAuth(r, "user_deleted", userID, "success", "", "target_user_id", userID, "username", account.user.Username)
	s.expireSessionCookie(w, r)
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

// handleRevokeSession ends one of the signed-in user's own sessions
// (AUTH-08 session management).
func (s *Server) handleRevokeSession(w http.ResponseWriter, r *http.Request) {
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
	if err := s.store.RevokeSession(r.Context(), userID, r.PostForm.Get("token_hash")); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.renderProfileProblems(w, r, map[string]string{"sessions": "that session is already gone."})
			return
		}
		s.fail(w, r, err)
		return
	}
	s.auditAuth(r, "session_revoked", userID, "success", "")
	profile, err := s.profilePathForUserID(r.Context(), userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, profile+"?done=session-revoked", http.StatusSeeOther)
}

// handleRevokeOtherSessions signs out every other session of the user.
func (s *Server) handleRevokeOtherSessions(w http.ResponseWriter, r *http.Request) {
	userID, tokenHash, ok, err := s.sessionUser(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !ok {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	if err := s.store.RevokeOtherSessions(r.Context(), userID, tokenHash); err != nil {
		s.fail(w, r, err)
		return
	}
	s.auditAuth(r, "sessions_revoked", userID, "success", "")
	profile, err := s.profilePathForUserID(r.Context(), userID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, profile+"?done=sessions-revoked", http.StatusSeeOther)
}

func (s *Server) expireSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: s.isHTTPS(r),
	})
}
