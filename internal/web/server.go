// Package web serves the public status pages and the admin interface.
package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"uppies/internal/alert"
	"uppies/internal/identity"
	"uppies/internal/store"
)

//go:embed templates/*.html templates/layouts/*.html templates/partials/*.html
var templateFiles embed.FS

//go:embed static
var staticFiles embed.FS

//go:embed styles/*.css
var stylesheetFiles embed.FS

// maxFormBytes caps the size of a posted form.
const maxFormBytes = 64 << 10

// Server holds what the handlers need.
type Server struct {
	store *store.Store
	log   *slog.Logger
	// monitorsChanged tells the check engine that monitors were added, edited or removed.
	monitorsChanged func()
	// mailer sends alert and password-reset emails. It is nil when SMTP is not configured.
	mailer                     *alert.Mailer
	pages                      map[string]*template.Template
	appCSS                     []byte
	loginAttempts              *attemptLimiter
	oidcStarts                 *attemptLimiter
	resetAttempts              *attemptLimiter
	oidc                       identity.Provider
	oidcAllowedDomainsOverride string
	publicURL                  string
	trustedProxies             []netip.Prefix
	setupToken                 string
	mfaKey                     []byte
	now                        func() time.Time
	startedAt                  time.Time
}

// Options contains optional web-server integrations.
type Options struct {
	OIDC               identity.Provider
	OIDCAllowedDomains string
	PublicURL          string
	// TrustedProxies is a comma-separated list of IPs/CIDRs whose
	// X-Forwarded-For/X-Forwarded-Proto headers are honored. Empty
	// trusts nobody.
	TrustedProxies string
	// SetupToken, when set, must be presented to claim the first
	// admin account on a fresh install (UPPIES_SETUP_TOKEN).
	SetupToken string
	// MFAEncryptionKey is the base64 32-byte key encrypting TOTP
	// secrets at rest (UPPIES_MFA_ENCRYPTION_KEY). Empty disables
	// enrollment and fails closed for enrolled accounts.
	MFAEncryptionKey string
}

// New builds the server. monitorsChanged is called after every monitor
// change. mailer may be nil.
func New(st *store.Store, log *slog.Logger, monitorsChanged func(), mailer *alert.Mailer) (*Server, error) {
	return NewWithOptions(st, log, monitorsChanged, mailer, Options{})
}

// NewWithOptions builds the server with optional integrations.
func NewWithOptions(st *store.Store, log *slog.Logger, monitorsChanged func(), mailer *alert.Mailer, options Options) (*Server, error) {
	allowedDomainsOverride := ""
	if options.OIDCAllowedDomains != "" {
		var err error
		allowedDomainsOverride, err = normalizeOIDCAllowedDomains(options.OIDCAllowedDomains)
		if err != nil {
			return nil, fmt.Errorf("invalid OIDC allowed domains: %w", err)
		}
	}
	publicURL, err := normalizePublicURL(options.PublicURL)
	if err != nil {
		return nil, fmt.Errorf("invalid public URL: %w", err)
	}
	trustedProxies, err := parseTrustedProxies(options.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("invalid trusted proxies: %w", err)
	}
	mfaKey, err := parseMFAKey(options.MFAEncryptionKey)
	if err != nil {
		return nil, err
	}
	s := &Server{
		store:                      st,
		log:                        log,
		monitorsChanged:            monitorsChanged,
		mailer:                     mailer,
		oidc:                       options.OIDC,
		oidcAllowedDomainsOverride: allowedDomainsOverride,
		publicURL:                  publicURL,
		trustedProxies:             trustedProxies,
		setupToken:                 options.SetupToken,
		mfaKey:                     mfaKey,
		pages:                      make(map[string]*template.Template),
		loginAttempts:              newAttemptLimiter(maxLoginFailures),
		oidcStarts:                 newAttemptLimiter(maxOIDCStarts),
		resetAttempts:              newAttemptLimiter(maxPasswordResetAttempts),
		now:                        time.Now,
		startedAt:                  time.Now(),
	}
	names := []string{
		"index.html", "index_incidents_archive.html", "status.html", "error.html", "setup.html", "login.html", "reset_password.html", "mfa_challenge.html", "mfa_enroll.html", "dashboard.html",
		"project.html", "monitor_form.html", "monitor_view.html", "incident_new.html", "incident.html", "settings.html", "history.html", "monitor.html", "alerts.html", "monitors.html", "maintenance.html", "maintenance_history.html", "editor.html", "projects.html", "appearance.html", "instance.html", "users.html", "profile.html", "api_tokens.html",
	}
	icons, err := staticFiles.ReadFile("static/icons.svg")
	if err != nil {
		return nil, err
	}
	// The sidebar can paint its icons before the external sprite loads.
	sidebarSymbols := template.HTML(strings.Replace(string(icons), "<svg ",
		`<svg class="sidebar-symbols" width="0" height="0" aria-hidden="true" `, 1))
	// The numbered files are read in filename order to preserve the cascade.
	stylesheets, err := fs.ReadDir(stylesheetFiles, "styles")
	if err != nil {
		return nil, err
	}
	for _, stylesheet := range stylesheets {
		data, err := stylesheetFiles.ReadFile("styles/" + stylesheet.Name())
		if err != nil {
			return nil, err
		}
		s.appCSS = append(s.appCSS, data...)
	}
	assets := make(map[string]string)
	for _, name := range []string{"tokens.css", "app.css", "admin.js", "noscript.css", "tz.js"} {
		data := s.appCSS
		if name != "app.css" {
			data, err = staticFiles.ReadFile("static/" + name)
			if err != nil {
				return nil, err
			}
		}
		hash := sha256.Sum256(data)
		assets[name] = "/static/" + name + "?v=" + hex.EncodeToString(hash[:8])
	}
	pageAssets := template.FuncMap{
		"sidebarSymbols": func() template.HTML { return sidebarSymbols },
		"assetURL":       func(name string) string { return assets[name] },
	}
	for _, name := range names {
		page, err := template.New("base.html").Funcs(templateFuncs).Funcs(pageAssets).
			ParseFS(templateFiles, "templates/base.html", "templates/layouts/*.html", "templates/partials/*.html", "templates/"+name)
		if err != nil {
			return nil, err
		}
		s.pages[name] = page
	}
	return s, nil
}

// Handler returns the routes wrapped in the security middleware.
func (s *Server) Handler() (http.Handler, error) {
	static, err := fs.Sub(staticFiles, "static")
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()

	// Public entry points.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /static/app.css", func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "app.css", time.Time{}, bytes.NewReader(s.appCSS))
	})
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /status-pages", s.handlePublicList)
	mux.HandleFunc("GET /incidents", s.handleIndexIncidents)
	mux.HandleFunc("GET /robots.txt", s.handleRobots)
	mux.HandleFunc("GET /sitemap.xml", s.handleSitemap)
	mux.HandleFunc("GET /theme.css", s.handleInstanceTheme)
	mux.HandleFunc("GET /sign-in-background", s.handleSignInBackground)
	mux.HandleFunc("GET /favicon.ico", s.handleInstanceFavicon)
	mux.HandleFunc("GET /logo", s.handleInstanceLogo)
	mux.HandleFunc("GET /s/{slug}", s.handleStatusPage)
	mux.HandleFunc("GET /s/{slug}/history", s.handleHistory)
	mux.HandleFunc("GET /s/{slug}/theme.css", s.handleTheme)
	mux.HandleFunc("GET /s/{slug}/badge.svg", s.handleBadge)
	mux.HandleFunc("GET /s/{slug}/88x31.png", s.handlePageBadge)
	mux.HandleFunc("GET /s/{slug}/88x31.svg", s.handlePageBadge)
	mux.HandleFunc("GET /s/{slug}/monitors/{id}", s.handleMonitorPage)
	mux.HandleFunc("GET /s/{slug}/monitors/{id}/{badge}", s.handleMonitorBadge)
	mux.HandleFunc("GET /s/{slug}/images/{kind}", s.handleImage)
	// A push monitor's job reports in here. The token in the path is the credential.
	mux.HandleFunc("GET /push/{token}", s.handlePush)
	mux.HandleFunc("POST /push/{token}", s.handlePush)
	mux.HandleFunc("GET /admin", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/overview", http.StatusMovedPermanently)
	})
	mux.HandleFunc("GET /admin/setup", s.handleSetupForm)
	mux.HandleFunc("POST /admin/setup", s.handleSetup)
	mux.HandleFunc("GET /admin/login", s.handleLoginForm)
	mux.HandleFunc("POST /admin/login", s.handleLogin)
	mux.HandleFunc("GET /admin/login/mfa", s.handleMFAChallengeForm)
	mux.HandleFunc("POST /admin/login/mfa", s.handleMFAChallenge)
	mux.HandleFunc("GET /admin/login/mfa/enroll", s.handleMFAEnrollChallengeForm)
	mux.HandleFunc("POST /admin/login/mfa/enroll", s.handleMFAEnrollChallenge)
	mux.HandleFunc("GET /admin/reset-password", s.handleResetPasswordForm)
	mux.HandleFunc("GET /admin/email-change/confirm", s.handleConfirmEmailChange)
	mux.HandleFunc("POST /admin/reset-password", s.handleResetPassword)
	mux.HandleFunc("POST /auth/oidc/start", s.handleOIDCStart)
	mux.HandleFunc("GET /auth/oidc/callback", s.handleOIDCCallback)

	admin := func(pattern string, handler http.HandlerFunc) {
		mux.Handle(pattern, s.requireAdmin(handler))
	}
	signedIn := func(pattern string, handler http.HandlerFunc) {
		mux.Handle(pattern, s.requireSignedIn(handler))
	}
	monitorReader := func(pattern string, handler http.HandlerFunc) {
		mux.Handle(pattern, s.requireMonitorReader(handler))
	}
	monitorEditor := func(pattern string, handler http.HandlerFunc) {
		mux.Handle(pattern, s.requireMonitorEditor(handler))
	}
	signedIn("POST /admin/logout", s.handleLogout)
	signedIn("GET /overview", s.handleDashboard)
	admin("POST /admin/appearance/site", s.handleSaveSiteAppearance)
	admin("POST /admin/appearance/sign-in", s.handleSaveSignInPage)
	admin("POST /admin/appearance/favicon", s.handleSaveFavicon)
	admin("POST /admin/appearance/logo", s.handleSaveLogo)
	admin("GET /admin/instance", s.handleInstance)
	admin("POST /admin/instance", s.handleSaveInstance)
	admin("GET /admin/users", s.handleUsers)
	admin("POST /admin/users", s.handleCreateUser)
	admin("POST /admin/users/{id}", s.handleUpdateUser)
	admin("POST /admin/users/{id}/delete", s.handleDeleteUser)
	admin("POST /admin/users/{id}/password", s.handleAdminSetPassword)
	admin("POST /admin/users/{id}/reset", s.handleSendPasswordReset)
	signedIn("GET /admin/profile", s.handleProfile)
	signedIn("POST /admin/profile", s.handleUpdateProfile)
	signedIn("POST /admin/profile/password", s.handleChangePassword)
	signedIn("GET /admin/profile/mfa/enroll", s.handleMFAEnrollPage)
	signedIn("POST /admin/profile/mfa/enroll", s.handleMFAEnroll)
	signedIn("POST /admin/profile/mfa/disable", s.handleMFADisable)
	signedIn("POST /admin/profile/mfa/recovery", s.handleMFARecovery)
	signedIn("POST /admin/profile/delete", s.handleDeleteOwnUser)
	signedIn("POST /admin/profile/sessions/revoke", s.handleRevokeSession)
	signedIn("POST /admin/profile/sessions/revoke-others", s.handleRevokeOtherSessions)
	signedIn("POST /admin/auth/oidc/link", s.handleOIDCLinkStart)
	signedIn("POST /admin/auth/oidc/unlink", s.handleOIDCUnlink)
	for _, profileRoute := range []struct {
		prefix string
		role   string
	}{
		{prefix: "/editor", role: store.RoleEditor},
		{prefix: "/viewer", role: store.RoleViewer},
	} {
		registerProfile := func(pattern string, handler http.HandlerFunc) {
			mux.Handle(pattern, s.requireRoles(handler, profileRoute.role))
		}
		profile := profileRoute.prefix + "/profile"
		registerProfile("GET "+profile, s.handleProfile)
		registerProfile("POST "+profile, s.handleUpdateProfile)
		registerProfile("POST "+profile+"/password", s.handleChangePassword)
		registerProfile("GET "+profile+"/mfa/enroll", s.handleMFAEnrollPage)
		registerProfile("POST "+profile+"/mfa/enroll", s.handleMFAEnroll)
		registerProfile("POST "+profile+"/mfa/disable", s.handleMFADisable)
		registerProfile("POST "+profile+"/mfa/recovery", s.handleMFARecovery)
		registerProfile("POST "+profile+"/delete", s.handleDeleteOwnUser)
		registerProfile("POST "+profile+"/sessions/revoke", s.handleRevokeSession)
		registerProfile("POST "+profile+"/sessions/revoke-others", s.handleRevokeOtherSessions)
		registerProfile("POST "+profileRoute.prefix+"/auth/oidc/link", s.handleOIDCLinkStart)
		registerProfile("POST "+profileRoute.prefix+"/auth/oidc/unlink", s.handleOIDCUnlink)
	}
	admin("GET /admin/api-tokens", s.handleAPITokens)
	admin("POST /admin/api-tokens", s.handleCreateAPIToken)
	admin("GET /admin/api-tokens/{id}", s.handleAPIToken)
	admin("POST /admin/api-tokens/{id}/permissions", s.handleAPITokenPermissions)
	admin("POST /admin/api-tokens/{id}/revoke", s.handleRevokeAPIToken)
	for _, prefix := range []string{"/admin", "/editor", "/viewer"} {
		monitorReader("GET "+prefix+"/status-pages", s.handleProjects)
		monitorEditor("POST "+prefix+"/status-pages", s.handleCreateProject)
		monitorEditor("POST "+prefix+"/status-pages/order", s.handleOrderProjects)
		monitorReader("GET "+prefix+"/status-pages/{id}", s.handleProject)
		monitorEditor("GET "+prefix+"/status-pages/{id}/editor", s.handleEditor)
		monitorEditor("POST "+prefix+"/status-pages/{id}/delete", s.handleDeleteProject)
		monitorEditor("POST "+prefix+"/status-pages/{id}/placements", s.handleSavePlacements)
		monitorEditor("POST "+prefix+"/status-pages/{id}/look", s.handleSaveLook)
		monitorReader("GET "+prefix+"/status-pages/{id}/maintenance", s.handleMaintenanceHistory)
		monitorEditor("POST "+prefix+"/status-pages/{id}/maintenance", s.handleCreateMaintenance)
		monitorReader("GET "+prefix+"/status-pages/{id}/maintenance/{window}", s.handleMaintenanceWindow)
		monitorEditor("POST "+prefix+"/status-pages/{id}/maintenance/{window}/end", s.handleEndMaintenance)
		monitorEditor("POST "+prefix+"/status-pages/{id}/maintenance/{window}/updates", s.handleAddMaintenanceUpdate)
		monitorEditor("POST "+prefix+"/status-pages/{id}/maintenance/{window}/updates/{update}/edit", s.handleEditMaintenanceUpdate)
		monitorEditor("POST "+prefix+"/status-pages/{id}/maintenance/{window}/delete", s.handleDeleteMaintenance)
		monitorEditor("GET "+prefix+"/status-pages/{id}/settings", s.handleSettings)
		monitorEditor("POST "+prefix+"/status-pages/{id}/settings", s.handleUpdateSettings)
		monitorEditor("POST "+prefix+"/status-pages/{id}/images", s.handleUpdateImages)
		monitorEditor("GET "+prefix+"/status-pages/{id}/monitors/new", s.handleNewMonitorOnPage)
		monitorEditor("GET "+prefix+"/status-pages/{id}/incidents/new", s.handleNewIncidentForm)
		monitorEditor("POST "+prefix+"/status-pages/{id}/incidents", s.handleCreateIncident)
		signedIn("GET "+prefix+"/appearance", s.handleAppearance)
		signedIn("POST "+prefix+"/appearance/preferences", s.handleSaveUserAppearance)
	}
	for _, prefix := range []string{"/admin", "/editor", "/viewer"} {
		monitorReader("GET "+prefix+"/alerts", s.handleAlerts)
		monitorEditor("POST "+prefix+"/alerts", s.handleCreateChannel)
		monitorEditor("POST "+prefix+"/alerts/{channel}/body", s.handleUpdateWebhookBody)
		monitorEditor("POST "+prefix+"/alerts/{channel}/delete", s.handleDeleteChannel)
		monitorEditor("POST "+prefix+"/alerts/{channel}/test", s.handleTestChannel)
	}
	for _, prefix := range []string{"/admin", "/editor", "/viewer"} {
		monitorReader("GET "+prefix+"/monitors", s.handleMonitors)
		monitorEditor("GET "+prefix+"/monitors/new", s.handleNewMonitorForm)
		monitorEditor("POST "+prefix+"/monitors", s.handleCreateMonitor)
		monitorEditor("POST "+prefix+"/monitors/order", s.handleOrderMonitors)
		monitorReader("GET "+prefix+"/monitors/{id}", s.handleMonitorAccess)
		monitorEditor("POST "+prefix+"/monitors/{id}", s.handleUpdateMonitor)
		monitorEditor("POST "+prefix+"/monitors/{id}/push-token", s.handleRegeneratePushToken)
		// Refresh the page without generating or redisplaying the address.
		monitorEditor("GET "+prefix+"/monitors/{id}/push-token", s.handleEditMonitorForm)
		monitorEditor("POST "+prefix+"/monitors/{id}/delete", s.handleDeleteMonitor)
	}
	monitorReader("GET /admin/incidents/{id}", s.handleIncident)
	monitorEditor("POST /admin/incidents/{id}/updates", s.handleAddIncidentUpdate)
	monitorEditor("POST /admin/incidents/{id}/updates/{update}/edit", s.handleEditIncidentUpdate)
	monitorEditor("POST /admin/incidents/{id}/publish", s.handlePublishIncident)
	monitorEditor("POST /admin/incidents/{id}/delete", s.handleDeleteIncident)

	s.registerAPI(mux)
	crossOrigin := http.NewCrossOriginProtection()
	crossOrigin.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAPIPath(r.URL.Path) {
			w.Header().Set("Cache-Control", "no-store")
			s.apiError(w, r, http.StatusForbidden, "cross_origin", "Cross-origin writes are not allowed.")
			return
		}
		http.Error(w, crossOrigin.Check(r).Error(), http.StatusForbidden)
	}))
	// Scheduled jobs are not browsers, and the token already proves who calls.
	crossOrigin.AddInsecureBypassPattern("POST /push/{token}")
	return crossOrigin.Handler(s.securityHeaders(limitBody(s.roleResourceAliases(mux, "monitors", "projects", "status-pages", "alerts", "appearance")))), nil
}

// isPrivatePath reports whether a path belongs to the authenticated
// interface (or the sign-in/OIDC entry points), where responses must be
// neither indexed nor cached by shared browsers or proxies (AUTH-09).
func isPrivatePath(path string) bool {
	return path == "/admin" || path == "/overview" ||
		strings.HasPrefix(path, "/admin/") ||
		strings.HasPrefix(path, "/editor/") ||
		strings.HasPrefix(path, "/viewer/") ||
		strings.HasPrefix(path, "/auth/")
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'self'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		if s.isHTTPS(r) {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		if isPrivatePath(r.URL.Path) {
			h.Set("X-Robots-Tag", "noindex")
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := int64(maxFormBytes)
		switch {
		case strings.HasSuffix(r.URL.Path, "/images"):
			limit = maxUploadBytes
		case r.URL.Path == "/admin/appearance/sign-in":
			limit = maxBackgroundUploadBytes
		case r.URL.Path == "/admin/appearance/favicon", r.URL.Path == "/admin/appearance/logo":
			limit = maxUploadBytes
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}

// logPath returns the request path safe for logs: push-monitor
// capability URLs carry their credential in the path, so the token
// segment is redacted wherever a path is logged (AUTH-18).
func logPath(r *http.Request) string {
	if strings.HasPrefix(r.URL.Path, "/push/") {
		return "/push/{token}"
	}
	return r.URL.Path
}

// render writes a page. data must have the fields base.html reads.
func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, page string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.pages[page].Execute(w, data); err != nil {
		s.log.Error("render page", "page", page, "path", logPath(r), "error", err)
	}
}

// errorPage is the data of error.html.
type errorPage struct {
	Chrome  chrome
	Heading string
	Message string
}

// fail answers a request that could not be served and logs unexpected errors.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.render(w, r, http.StatusNotFound, "error.html", errorPage{
			Chrome:  chrome{Title: "not found", Auth: true},
			Heading: "page not found",
			Message: "this page does not exist, or it was removed.",
		})
	case errors.As(err, &tooLarge):
		s.render(w, r, http.StatusRequestEntityTooLarge, "error.html", errorPage{
			Chrome:  chrome{Title: "too large", Auth: true},
			Heading: "that form is too large.",
			Message: "shorten the text or choose a smaller file, then try again.",
		})
	default:
		s.log.Error("request failed", "method", r.Method, "path", logPath(r), "error", err)
		s.render(w, r, http.StatusInternalServerError, "error.html", errorPage{
			Chrome:  chrome{Title: "error", Auth: true},
			Heading: "something broke on our side.",
			Message: "try again in a moment.",
		})
	}
}

// pathID reads the {id} path value. A value that is not a number is a missing page.
func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, store.ErrNotFound
	}
	return id, nil
}

// chrome is what base.html needs on every page.
type chrome struct {
	Title string
	Admin bool // show the admin navigation
	Role  string
	// RolePrefix and ProfilePath keep profile URLs in the signed-in user's namespace.
	RolePrefix  string
	ProfilePath string
	// Auth marks the pages that centre one card on the screen: sign-in, setup,
	// the public list and errors.
	Auth bool
	// SignInLink puts a sign-in link under the card in place of the link to the status pages.
	SignInLink bool
	// Unbranded drops the "uppies" suffix from the browser title.
	Unbranded bool
	// Nav is the sidebar of the admin pages.
	Nav nav
	// Brand is the instance name shown as the wordmark. Empty means "uppies".
	Brand string
	// AuthLayout and AuthBackground are the sign-in page choices from the
	// instance settings. Empty on the other card pages, which stay plain and centred.
	AuthLayout     string
	AuthBackground string
	// AuthImage is the version of the uploaded background, or 0 when there is none.
	AuthImage int64
	// Logo is the version of the install's logo, or 0 when there is none. The
	// install's name shows it in place of the status icon.
	Logo int64
	// Location is the zone the admin pages show times in.
	Location *time.Location
	// Zone names the zone a public page shows its times in. A page that sets
	// it loads tz.js, which saves the browser's zone and reloads once when it
	// differs.
	Zone string
	// Favicon is the address of the install's own favicon, empty when it has
	// none, in which case the built-in one is linked. A status page with a
	// favicon of its own links that one after it, and the later link wins.
	Favicon string
	// Description is the page's description for search engines and link
	// previews. Empty means the title is used.
	Description  string
	CanonicalURL string
	SocialImage  string
	SiteName     string
	NoIndex      bool
	BrandLink    string
}

func (c chrome) DocumentTitle() string {
	if c.Unbranded {
		return c.Title
	}
	return c.Title + " · uppies"
}

// nav is the admin sidebar: where you are, and every project with its state.
type nav struct {
	// Section is the sidebar entry of the current page: "overview",
	// "appearance", "instance" or "users". Empty on a status page's own pages.
	Section  string
	Projects []navProject
}

type navProject struct {
	store.Project
	State   string // the worst state among the project's monitors
	Down    int
	Current bool
	// LogoVersion is set when the project has a logo to show as its icon.
	LogoVersion int64
}

var templateFuncs = template.FuncMap{
	"embedAttr": template.HTMLEscapeString,
	// local shows a time in the given zone with its offset, which stays
	// unambiguous where zone abbreviations do not.
	"local": func(zone *time.Location, ms int64) string {
		if zone == nil || zone == time.UTC {
			return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04") + " utc"
		}
		return time.UnixMilli(ms).In(zone).Format("2006-01-02 15:04 -07:00")
	},
	"rfc3339": func(ms int64) string {
		return time.UnixMilli(ms).UTC().Format(time.RFC3339)
	},
	"contains": slices.Contains[[]int64],
	// pair passes two values to a template that takes one.
	"pair": func(first, second any) struct{ First, Second any } {
		return struct{ First, Second any }{first, second}
	},
	"kindIcon": func(kind string) string {
		return kindIcons[kind]
	},
	"channelIcon": func(kind string) string {
		return channelIcons[kind]
	},
	"displayLabel": func(display string) string {
		return displayLabels[display]
	},
	"kindLabel": func(kind string) string {
		return kindLabels[kind]
	},
	// daysUntil counts whole days from now to a time, for certificate expiry.
	"daysUntil": func(ms int64) int {
		return int(time.Until(time.UnixMilli(ms)).Hours() / 24)
	},
	"seconds": func(ms int) int {
		return ms / 1000
	},
	"markdown":   renderMarkdown,
	"longUpdate": longUpdate,
}
