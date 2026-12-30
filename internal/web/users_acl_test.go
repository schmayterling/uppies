package web

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"uppies/internal/alert"
	"uppies/internal/health"
	"uppies/internal/store"
)

func loginUserForTest(t *testing.T, s *site, username, password string) *http.Client {
	t.Helper()
	client := newOIDCBrowser(t)
	response := s.post(t, client, "/admin/login", url.Values{
		"username": {username},
		"password": {password},
	}, nil)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/overview" {
		t.Fatalf("sign in %q: got %d to %q", username, response.StatusCode, response.Header.Get("Location"))
	}
	return client
}

func TestRoleAuthorizationAndViewerReadOnlyUI(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	projectID, err := s.store.CreateProject(ctx, "status", "Status", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.CreateUserWithRole(ctx, "editor", "", store.RoleEditor, hashPassword("editor-password"), 1); err != nil {
		t.Fatal(err)
	}
	editor := loginUserForTest(t, s, "editor", "editor-password")
	if status, _ := s.get(t, editor, "/admin/users"); status != http.StatusForbidden {
		t.Fatalf("editor can read users: got %d, want 403", status)
	}
	if response, err := editor.Get(s.server.URL + "/admin/monitors"); err != nil {
		t.Fatal(err)
	} else {
		if response.StatusCode != http.StatusFound || response.Header.Get("Location") != "/editor/monitors" {
			t.Fatalf("editor monitors alias: got %d to %q", response.StatusCode, response.Header.Get("Location"))
		}
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, alias := range []struct {
		path, location string
	}{
		{"/admin/alerts", "/editor/alerts"},
		{"/admin/appearance", "/editor/appearance"},
		{"/admin/status-pages", "/editor/status-pages"},
		{"/admin/projects", "/editor/status-pages"},
	} {
		response, err := editor.Get(s.server.URL + alias.path)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusFound || response.Header.Get("Location") != alias.location {
			t.Errorf("editor status-page alias %s: got %d to %q", alias.path, response.StatusCode, response.Header.Get("Location"))
		}
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if response, err := editor.Get(s.server.URL + "/admin/profile"); err != nil {
		t.Fatal(err)
	} else {
		if response.StatusCode != http.StatusFound || response.Header.Get("Location") != "/editor/profile" {
			t.Fatalf("editor profile alias: got %d to %q", response.StatusCode, response.Header.Get("Location"))
		}
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if status, profile := s.get(t, editor, "/editor/profile"); status != http.StatusOK ||
		!strings.Contains(profile, `href="/editor/profile"`) ||
		!strings.Contains(profile, `action="/editor/profile/password"`) {
		t.Fatalf("editor profile route/actions: status=%d page=%q", status, profile)
	}
	if response := s.post(t, editor, "/editor/profile", url.Values{"username": {"editor"}}, nil); response.StatusCode != http.StatusSeeOther ||
		response.Header.Get("Location") != "/editor/profile?done=profile" {
		t.Fatalf("editor profile update route: got %d to %q", response.StatusCode, response.Header.Get("Location"))
	}
	if status, _ := s.get(t, editor, "/viewer/profile"); status != http.StatusForbidden {
		t.Fatalf("editor accessed viewer profile path: got %d", status)
	}
	for _, path := range []string{
		"/overview", "/editor/monitors", "/editor/status-pages", "/editor/status-pages/" + int64Path(projectID),
		"/editor/status-pages/" + int64Path(projectID) + "/editor", "/editor/status-pages/" + int64Path(projectID) + "/settings",
		"/editor/alerts", "/editor/appearance",
	} {
		if status, _ := s.get(t, editor, path); status != http.StatusOK {
			t.Errorf("editor cannot read %s: got %d", path, status)
		}
	}
	if status, pages := s.get(t, editor, "/editor/status-pages"); status != http.StatusOK ||
		!strings.Contains(pages, `href="/editor/status-pages/`) ||
		!strings.Contains(pages, `action="/editor/status-pages/order"`) {
		t.Fatalf("editor status-page route/actions: status=%d page=%q", status, pages)
	}
	if status, monitorsPage := s.get(t, editor, "/editor/monitors"); status != http.StatusOK ||
		!strings.Contains(monitorsPage, `href="/editor/monitors/new"`) ||
		!strings.Contains(monitorsPage, `href="/editor/monitors" title="monitors" aria-current="page"`) {
		t.Fatalf("editor monitors route/actions: status=%d page=%q", status, monitorsPage)
	}
	response := s.post(t, editor, "/editor/status-pages", url.Values{"name": {"Editor page"}, "slug": {"editor-page"}}, nil)
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("editor could not create a status page: got %d", response.StatusCode)
	}
	response = s.post(t, editor, "/editor/alerts", url.Values{"kind": {"webhook"}, "url": {"https://hooks.example.test/secret"}}, nil)
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("editor could not create an alert channel: got %d", response.StatusCode)
	}
	if status, alertPage := s.get(t, editor, "/editor/alerts"); status != http.StatusOK ||
		!strings.Contains(alertPage, `href="/editor/alerts?edit_body=1"`) ||
		!strings.Contains(alertPage, `action="/editor/alerts/1/test"`) {
		t.Fatalf("editor alert route/actions: status=%d page=%q", status, alertPage)
	}
	monitor := url.Values{
		"name": {"editor monitor"}, "kind": {"http"}, "target": {"https://example.test"},
		"interval_s": {"60"}, "timeout_s": {"5"}, "retries": {"2"},
		"retry_interval_s": {"20"}, "recovery_checks": {"2"},
		"auto_create_incident": {store.IncidentAutomationOff},
	}
	if response := s.post(t, editor, "/admin/monitors", monitor, nil); response.StatusCode != http.StatusTemporaryRedirect ||
		response.Header.Get("Location") != "/editor/monitors" {
		t.Fatalf("editor monitor write alias: got %d to %q, want 307 to /editor/monitors", response.StatusCode, response.Header.Get("Location"))
	}
	if response := s.post(t, editor, "/editor/monitors", monitor, nil); response.StatusCode != http.StatusSeeOther {
		t.Fatalf("editor could not create monitor: got %d", response.StatusCode)
	}
	monitors, err := s.store.Monitors(ctx)
	if err != nil || len(monitors) != 1 {
		t.Fatalf("monitors after editor create: got %d err=%v", len(monitors), err)
	}
	monitorID := monitors[0].ID
	if status, monitorsPage := s.get(t, editor, "/editor/monitors"); status != http.StatusOK ||
		!strings.Contains(monitorsPage, `action="/editor/monitors/order"`) ||
		!strings.Contains(monitorsPage, `href="/editor/monitors/`) {
		t.Fatalf("editor monitor ordering route: status=%d page=%q", status, monitorsPage)
	}
	placements := []store.Placement{{MonitorID: monitorID, Category: "web services"}}
	if err := s.store.SetPlacements(ctx, projectID, placements); err != nil {
		t.Fatal(err)
	}
	monitor.Set("name", "edited monitor")
	if response := s.post(t, editor, "/editor/monitors/"+int64Path(monitors[0].ID), monitor, nil); response.StatusCode != http.StatusSeeOther {
		t.Fatalf("editor could not update monitor: got %d", response.StatusCode)
	}
	updated, err := s.store.Monitor(ctx, monitors[0].ID)
	if err != nil || updated.Name != "edited monitor" {
		t.Fatalf("monitor after editor update: %+v err=%v", updated, err)
	}

	const firstError = "dial tcp 192.0.2.1:443: connection refused"
	const lastError = "dial tcp 192.0.2.2:443: timeout"
	down := health.Tracker{Status: health.Down, FailingSinceMs: 1000}
	if err := s.store.RecordCheck(ctx, store.CheckResult{
		MonitorID: monitorID, AtMs: 1000, Error: firstError, Step: health.Step{Tracker: down, Change: health.WentDown},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.RecordCheck(ctx, store.CheckResult{
		MonitorID: monitorID, AtMs: 2000, Error: lastError, Step: health.Step{Tracker: down},
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.store.CreateUserWithRole(ctx, "viewer", "", store.RoleViewer, hashPassword("viewer-password"), 2); err != nil {
		t.Fatal(err)
	}
	viewer := loginUserForTest(t, s, "viewer", "viewer-password")
	viewerProfileStatus, profile := s.get(t, viewer, "/viewer/profile")
	if viewerProfileStatus != http.StatusOK ||
		!strings.Contains(profile, `href="/viewer/profile"`) ||
		!strings.Contains(profile, `action="/viewer/profile/password"`) {
		t.Fatalf("viewer profile route/actions: status=%d page=%q", viewerProfileStatus, profile)
	}
	inputAt := strings.Index(profile, `id="new"`)
	hintAt := strings.Index(profile, `id="new-password-help"`)
	if inputAt < 0 || hintAt < inputAt || !strings.Contains(profile, `aria-describedby="new-password-help"`) {
		t.Fatalf("password guidance is not associated below the new-password input: %q", profile)
	}
	if status, _ := s.get(t, viewer, "/editor/profile"); status != http.StatusForbidden {
		t.Fatalf("viewer accessed editor profile path: got %d", status)
	}
	status, overview := s.get(t, viewer, "/overview")
	if status != http.StatusOK || !strings.Contains(overview, updated.Name+" is down") {
		t.Fatalf("viewer dashboard missing the outage: status=%d", status)
	}
	if strings.Contains(overview, lastError) {
		t.Error("viewer dashboard exposes the latest check error")
	}
	status, page := s.get(t, viewer, "/viewer/monitors")
	if status != http.StatusOK || strings.Contains(page, `href="/viewer/monitors/new"`) ||
		strings.Contains(page, `action="/viewer/monitors/order"`) || !strings.Contains(page, `href="/viewer/monitors/`) ||
		strings.Contains(page, updated.Target) || strings.Contains(page, lastError) {
		t.Fatalf("viewer monitor list is not read-only: status=%d page=%q", status, page)
	}
	status, page = s.get(t, viewer, "/viewer/monitors/"+int64Path(monitorID))
	if status != http.StatusOK || strings.Contains(page, updated.Target) || strings.Contains(page, lastError) ||
		strings.Contains(page, `action="/admin/monitors/`) || strings.Contains(page, `name="target"`) ||
		!strings.Contains(page, `shown on <a href="/viewer/status-pages/`+int64Path(projectID)+`">Status</a>`) {
		t.Fatalf("viewer monitor detail is not read-only or exposes monitor configuration: status=%d page=%q", status, page)
	}
	for _, path := range []string{
		"/viewer/status-pages", "/viewer/status-pages/" + int64Path(projectID), "/viewer/alerts", "/viewer/appearance",
	} {
		if status, _ := s.get(t, viewer, path); status != http.StatusOK {
			t.Errorf("viewer cannot read %s: got %d", path, status)
		}
	}
	if status, pages := s.get(t, viewer, "/viewer/status-pages"); status != http.StatusOK ||
		!strings.Contains(pages, `href="/viewer/status-pages/`) ||
		strings.Contains(pages, `action="/viewer/status-pages`) {
		t.Fatalf("viewer status-page route is not read-only/canonical: status=%d page=%q", status, pages)
	}
	projectBase := "/viewer/status-pages/" + int64Path(projectID)
	status, projectPage := s.get(t, viewer, projectBase)
	if status != http.StatusOK || !strings.Contains(projectPage, updated.Name) || !strings.Contains(projectPage, "web services") ||
		!strings.Contains(projectPage, ">down</span>") || !strings.Contains(projectPage, "went down") {
		t.Errorf("viewer status page is missing the monitor, category or outage: status=%d", status)
	}
	if strings.Contains(projectPage, updated.Target) {
		t.Error("viewer status page exposes the monitor target")
	}
	if strings.Contains(projectPage, lastError) {
		t.Error("viewer status page exposes the latest check error")
	}
	if strings.Contains(projectPage, firstError) {
		t.Error("viewer timeline exposes the original check error")
	}
	for role, account := range map[string]struct {
		client *http.Client
		prefix string
	}{
		"admin":  {client: s.admin, prefix: "/admin"},
		"editor": {client: editor, prefix: "/editor"},
	} {
		client := account.client
		_, overview := s.get(t, client, "/overview")
		if !strings.Contains(overview, lastError) {
			t.Errorf("%s dashboard is missing the latest check error", role)
		}
		status, detail := s.get(t, client, account.prefix+"/status-pages/"+int64Path(projectID))
		if status != http.StatusOK || !strings.Contains(detail, updated.Target) ||
			!strings.Contains(detail, lastError) || !strings.Contains(detail, firstError) {
			t.Errorf("%s status page is missing monitor details: status=%d", role, status)
		}
	}
	if strings.Contains(projectPage, `action="`+projectBase+`/maintenance`) ||
		strings.Contains(projectPage, `action="`+projectBase+`/delete"`) ||
		strings.Contains(projectPage, `data-open-dialog="plan-maintenance"`) {
		t.Error("viewer status-page detail contains editing controls")
	}
	_, alertPage := s.get(t, viewer, "/viewer/alerts?edit_body=1")
	if strings.Contains(alertPage, `action="/viewer/alerts`) || strings.Contains(alertPage, "webhook_body") ||
		strings.Contains(alertPage, "hooks.example.test") {
		t.Error("viewer alert page contains editing controls or webhook body")
	}
	_, appearancePage := s.get(t, viewer, "/viewer/appearance")
	if strings.Contains(appearancePage, `action="/admin/appearance/site"`) ||
		!strings.Contains(appearancePage, `name="accent_hue"`) ||
		strings.Contains(appearancePage, `name="favicon"`) {
		t.Error("viewer appearance page exposes shared instance settings")
	}
	if !strings.Contains(appearancePage, `action="/viewer/appearance/preferences"`) {
		t.Error("viewer appearance form does not use its role-specific route")
	}
	if response := s.post(t, editor, "/editor/appearance/preferences", url.Values{
		"theme": {"dark"}, "accent_hue": {"25"},
	}, nil); response.StatusCode != http.StatusSeeOther {
		t.Fatalf("editor could not save personal appearance: got %d", response.StatusCode)
	}
	if response := s.post(t, viewer, "/viewer/appearance/preferences", url.Values{
		"theme": {"light"}, "accent_hue": {"330"},
	}, nil); response.StatusCode != http.StatusSeeOther {
		t.Fatalf("viewer could not save personal appearance: got %d", response.StatusCode)
	}
	_, editorCSS := s.get(t, editor, "/theme.css")
	_, viewerCSS := s.get(t, viewer, "/theme.css")
	_, adminCSS := s.get(t, s.admin, "/theme.css")
	if !strings.Contains(editorCSS, "color-scheme: dark") ||
		!strings.Contains(editorCSS, "0.075 25)") ||
		!strings.Contains(viewerCSS, "color-scheme: light;") ||
		!strings.Contains(viewerCSS, "0.075 330)") ||
		strings.Contains(viewerCSS, "color-scheme: dark;") ||
		strings.Contains(adminCSS, "color-scheme: dark;") ||
		!strings.Contains(adminCSS, "0.075 200)") {
		t.Errorf("admin theme stylesheet is not isolated by account: editor=%q viewer=%q admin=%q", editorCSS, viewerCSS, adminCSS)
	}
	if status, _ := s.get(t, viewer, "/viewer/monitors/new"); status != http.StatusForbidden {
		t.Fatalf("viewer opened monitor creation: got %d, want 403", status)
	}
	if response := s.post(t, viewer, "/viewer/monitors", monitor, nil); response.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer created a monitor: got %d, want 403", response.StatusCode)
	}
	if response := s.post(t, viewer, "/viewer/status-pages", url.Values{"name": {"Viewer page"}, "slug": {"viewer-page"}}, nil); response.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer created a status page: got %d, want 403", response.StatusCode)
	}
	if response := s.post(t, viewer, "/viewer/alerts", url.Values{"kind": {"webhook"}, "url": {"https://hooks.example.test/viewer"}}, nil); response.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer created an alert channel: got %d, want 403", response.StatusCode)
	}
	if status, _ := s.get(t, viewer, "/admin/users"); status != http.StatusForbidden {
		t.Fatalf("viewer can read users: got %d, want 403", status)
	}
	if response := s.post(t, editor, "/editor/monitors/"+int64Path(monitors[0].ID)+"/delete", nil, nil); response.StatusCode != http.StatusSeeOther {
		t.Fatalf("editor could not delete monitor: got %d", response.StatusCode)
	}
	if _, err := s.store.Monitor(ctx, monitors[0].ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("monitor after editor delete: %v", err)
	}
}

func TestCannotDemoteTheLastAdministrator(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	adminID, _, err := s.store.UserPasswordHash(ctx, "may")
	if err != nil {
		t.Fatal(err)
	}
	response := s.post(t, s.admin, "/admin/users/"+int64Path(adminID), url.Values{
		"username": {"may"}, "email": {""}, "role": {store.RoleEditor},
	}, nil)
	if response.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("demote last administrator: got %d, want 422", response.StatusCode)
	}
	user, err := s.store.UserByID(ctx, adminID)
	if err != nil || user.Role != store.RoleAdmin {
		t.Fatalf("last administrator changed: user=%+v err=%v", user, err)
	}
}

func TestAdminCanManageRolesAndSetPasswords(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	form := url.Values{
		"username": {"sam"}, "email": {"sam@example.test"}, "role": {store.RoleViewer},
		"password": {"initial-password"},
	}
	if response := s.post(t, s.admin, "/admin/users", form, nil); response.StatusCode != http.StatusSeeOther {
		t.Fatalf("admin create user: got %d", response.StatusCode)
	}
	userID, _, err := s.store.UserPasswordHash(ctx, "sam")
	if err != nil {
		t.Fatal(err)
	}
	user, err := s.store.UserByID(ctx, userID)
	if err != nil || user.Role != store.RoleViewer || user.Email != "sam@example.test" {
		t.Fatalf("created account = %+v, err=%v", user, err)
	}
	session := loginUserForTest(t, s, "sam", "initial-password")
	// Promote the viewer and update their administrator-managed contact address.
	if response := s.post(t, s.admin, "/admin/users/"+int64Path(userID), url.Values{
		"username": {"sam"}, "email": {"new@example.test"}, "role": {store.RoleEditor},
	}, nil); response.StatusCode != http.StatusSeeOther {
		t.Fatalf("admin update user: got %d", response.StatusCode)
	}
	user, err = s.store.UserByID(ctx, userID)
	if err != nil || user.Role != store.RoleEditor || user.Email != "new@example.test" {
		t.Fatalf("updated account = %+v, err=%v", user, err)
	}
	if response := s.post(t, s.admin, "/admin/users/"+int64Path(userID)+"/password", url.Values{
		"password": {"admin-set-password"}, "confirmation": {"admin-set-password"}, "current": {"correct-horse-battery"},
	}, nil); response.StatusCode != http.StatusSeeOther {
		t.Fatalf("admin set password: got %d", response.StatusCode)
	}
	if status, _ := s.get(t, session, "/admin/profile"); status != http.StatusSeeOther {
		t.Fatalf("admin password change preserved user's session: got %d", status)
	}
	if client := loginUserForTest(t, s, "sam", "admin-set-password"); client == nil {
		t.Fatal("sign in with admin-set password failed")
	}
}

func TestUsersRequireExactDeletionConfirmationAndSelfDelete(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	if err := s.store.CreateUserWithRole(ctx, "editor", "", store.RoleEditor, hashPassword("editor-password"), 1); err != nil {
		t.Fatal(err)
	}
	userID, _, err := s.store.UserPasswordHash(ctx, "editor")
	if err != nil {
		t.Fatal(err)
	}
	client := loginUserForTest(t, s, "editor", "editor-password")
	if response := s.post(t, client, "/admin/profile/delete", url.Values{"confirmation": {"wrong"}}, nil); response.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("self-delete without exact name: got %d", response.StatusCode)
	}
	if response := s.post(t, client, "/admin/profile/delete", url.Values{"confirmation": {"editor"}}, nil); response.StatusCode != http.StatusSeeOther ||
		response.Header.Get("Location") != "/admin/login" {
		t.Fatalf("self-delete: got %d to %q", response.StatusCode, response.Header.Get("Location"))
	}
	if _, err := s.store.UserByID(ctx, userID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted account still exists: %v", err)
	}
}

func fakeResetSMTP(t *testing.T) (string, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	received := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		reader := bufio.NewReader(conn)
		reply := func(line string) { _, _ = conn.Write([]byte(line + "\r\n")) }
		reply("220 test smtp")
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			switch {
			case strings.HasPrefix(line, "DATA"):
				reply("354 continue")
				var message strings.Builder
				for {
					line, err = reader.ReadString('\n')
					if err != nil {
						return
					}
					if line == ".\r\n" {
						break
					}
					message.WriteString(line)
				}
				received <- message.String()
				reply("250 accepted")
			case strings.HasPrefix(line, "QUIT"):
				reply("221 bye")
				return
			default:
				reply("250 ok")
			}
		}
	}()
	return listener.Addr().String(), received
}

func TestAdminEmailsOneTimePasswordResetLink(t *testing.T) {
	addr, email := fakeResetSMTP(t)
	s := newSiteWithMailer(t, Options{PublicURL: "https://status.example.test"}, &alert.Mailer{
		Addr: addr, From: "uppies@example.test",
	})
	ctx := context.Background()
	if err := s.store.CreateUserWithRole(ctx, "sam", "sam@example.test", store.RoleEditor, hashPassword("initial-password"), 1); err != nil {
		t.Fatal(err)
	}
	userID, _, err := s.store.UserPasswordHash(ctx, "sam")
	if err != nil {
		t.Fatal(err)
	}
	userSession := loginUserForTest(t, s, "sam", "initial-password")
	if response := s.post(t, s.admin, "/admin/users/"+int64Path(userID)+"/reset", nil, nil); response.StatusCode != http.StatusSeeOther ||
		response.Header.Get("Location") != "/admin/users?done=reset" {
		t.Fatalf("send reset email: got %d to %q", response.StatusCode, response.Header.Get("Location"))
	}
	message := <-email
	if !strings.Contains(message, "To: sam@example.test\r\n") ||
		!strings.Contains(message, "https://status.example.test/admin/reset-password?token=") {
		t.Fatalf("reset email is missing account or reset URL: %q", message)
	}
	_, tokenPart, ok := strings.Cut(message, "https://status.example.test/admin/reset-password?token=")
	if !ok {
		t.Fatal("reset token not found in email")
	}
	token, _, _ := strings.Cut(tokenPart, "\r\n")
	if token == "" || len(token) != 43 {
		t.Fatalf("invalid reset token in email: %q", token)
	}
	form := url.Values{"token": {token}, "password": {"reset-new-password"}, "confirmation": {"reset-new-password"}}
	if response := s.post(t, s.anonymous, "/admin/reset-password", form, nil); response.StatusCode != http.StatusSeeOther ||
		response.Header.Get("Location") != "/admin/login?reset=done" {
		t.Fatalf("consume reset link: got %d to %q", response.StatusCode, response.Header.Get("Location"))
	}
	if status, _ := s.get(t, userSession, "/admin/profile"); status != http.StatusSeeOther {
		t.Fatalf("reset did not sign the account out: got %d", status)
	}
	if response := s.post(t, s.anonymous, "/admin/reset-password", form, nil); response.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("reset link replay: got %d, want 422", response.StatusCode)
	}
	if client := loginUserForTest(t, s, "sam", "reset-new-password"); client == nil {
		t.Fatal("sign in with reset password failed")
	}
}

func TestPasswordResetRateLimitsInvalidTokens(t *testing.T) {
	s := newSite(t)
	form := url.Values{
		"token":        {strings.Repeat("x", 43)},
		"password":     {"a-long-enough-password"},
		"confirmation": {"a-long-enough-password"},
	}
	for i := 0; i < maxPasswordResetAttempts; i++ {
		if response := s.post(t, s.anonymous, "/admin/reset-password", form, nil); response.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("invalid reset attempt %d: got %d, want 422", i+1, response.StatusCode)
		}
	}
	response := s.post(t, s.anonymous, "/admin/reset-password", form, nil)
	if response.StatusCode != http.StatusTooManyRequests || response.Header.Get("Retry-After") != "300" {
		t.Fatalf("over-limit reset attempt: got %d with Retry-After %q", response.StatusCode, response.Header.Get("Retry-After"))
	}
}

func int64Path(id int64) string {
	return strconv.FormatInt(id, 10)
}

func TestChangePasswordCurrentPasswordIsThrottled(t *testing.T) {
	s := newSite(t)
	wrong := url.Values{
		"current":      {"not-my-password"},
		"new":          {"another-long-password"},
		"confirmation": {"another-long-password"},
	}
	for attempt := 1; attempt <= maxLoginFailures; attempt++ {
		if resp := s.post(t, s.admin, "/admin/profile/password", wrong, nil); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("wrong current password attempt %d: got %d, want 422", attempt, resp.StatusCode)
		}
	}
	right := url.Values{
		"current":      {"correct-horse-battery"},
		"new":          {"another-long-password"},
		"confirmation": {"another-long-password"},
	}
	resp := s.post(t, s.admin, "/admin/profile/password", right, nil)
	if resp.Header.Get("Retry-After") != "300" {
		t.Fatalf("throttled change password: got %d without Retry-After 300, want throttled response", resp.StatusCode)
	}
	// The password must be unchanged: verify against the stored hash
	// directly (HTTP login shares the same per-IP limiter in tests).
	users, err := s.store.Users(context.Background())
	if err != nil || len(users) != 1 {
		t.Fatalf("users: got %d err=%v, want 1", len(users), err)
	}
	hash, err := s.store.PasswordHashByID(context.Background(), users[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if matches, err := verifyPassword(hash, "correct-horse-battery"); err != nil || !matches {
		t.Fatalf("password changed despite throttling: matches=%v err=%v", matches, err)
	}
}

func TestNormalizePublicURL(t *testing.T) {
	for _, test := range []struct {
		input, want string
		wantErr     bool
	}{
		{"", "", false},
		{"https://status.example.test/", "https://status.example.test", false},
		{"http://localhost:8080", "http://localhost:8080", false},
		{"http://status.example.test", "", true},
		{"https://status.example.test/subpath", "", true},
		{"https://user@status.example.test", "", true},
	} {
		got, err := normalizePublicURL(test.input)
		if (err != nil) != test.wantErr || got != test.want {
			t.Errorf("normalizePublicURL(%q) = %q, err=%v; want %q err=%v", test.input, got, err, test.want, test.wantErr)
		}
	}
}

func TestAdminSetPasswordRequiresActingPassword(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	if err := s.store.CreateUserWithRole(ctx, "target", "", store.RoleEditor, hashPassword("initial-password"), 1); err != nil {
		t.Fatal(err)
	}
	targetID, _, err := s.store.UserPasswordHash(ctx, "target")
	if err != nil {
		t.Fatal(err)
	}
	path := "/admin/users/" + int64Path(targetID) + "/password"
	wrong := url.Values{"password": {"admin-set-password"}, "confirmation": {"admin-set-password"}, "current": {"not-my-password"}}
	if resp := s.post(t, s.admin, path, wrong, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("admin set password with wrong current: got %d, want 422", resp.StatusCode)
	}
	hash, err := s.store.PasswordHashByID(ctx, targetID)
	if err != nil {
		t.Fatal(err)
	}
	if matches, err := verifyPassword(hash, "initial-password"); err != nil || !matches {
		t.Fatalf("target password changed despite refused step-up: matches=%v err=%v", matches, err)
	}
	right := url.Values{"password": {"admin-set-password"}, "confirmation": {"admin-set-password"}, "current": {"correct-horse-battery"}}
	if resp := s.post(t, s.admin, path, right, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("admin set password with correct current: got %d, want 303", resp.StatusCode)
	}
	hash, err = s.store.PasswordHashByID(ctx, targetID)
	if err != nil {
		t.Fatal(err)
	}
	if matches, err := verifyPassword(hash, "admin-set-password"); err != nil || !matches {
		t.Fatalf("target password after step-up: matches=%v err=%v, want new password", matches, err)
	}
}
