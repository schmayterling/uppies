package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"uppies/internal/store"
)

// instancePage is the data of appearance.html and instance.html.
type instancePage struct {
	Chrome        chrome
	Instance      store.InstanceSettings
	UserTheme     string
	UserAccentHue int
	UserCustomHue bool
	Themes        []string
	Swatches      []int
	// Facts are read-only lines about this install.
	Facts    []figure
	Problems map[string]string
	Saved    bool
	// OIDCAllowedDomainsOverride is non-empty when the environment owns the
	// allowlist, in which case the instance setting is read-only.
	OIDCAllowedDomainsOverride string
	// Layouts and Backgrounds are the sign-in page choices.
	Layouts     []string
	Backgrounds []string
	// ListLayouts are the layouts of the public list of status pages.
	ListLayouts        []string
	AnnouncementColors []string
	// GraphFills are the ways a graph can be filled.
	GraphFills []string
	// BackgroundVersion is set when a sign-in background image is uploaded,
	// FaviconVersion when the install has a favicon, and LogoVersion when it
	// has a logo.
	BackgroundVersion int64
	FaviconVersion    int64
	LogoVersion       int64
	// ZoneName is the install's default timezone, and Zones the choices for it.
	ZoneName string
	Zones    []string
}

func (s *Server) instancePage(r *http.Request, title string) (instancePage, error) {
	page := instancePage{
		Chrome: s.adminChrome(r, title), Themes: themes, Swatches: accentSwatches,
		OIDCAllowedDomainsOverride: s.oidcAllowedDomainsOverride,
	}
	var err error
	page.Layouts, page.Backgrounds, page.ListLayouts = store.LoginLayouts, store.LoginBackgrounds, store.ListLayouts
	page.GraphFills = store.GraphFills
	page.AnnouncementColors = announcementColors
	page.Saved = r.URL.Query().Get("saved") == "1"
	page.Instance, err = s.store.Instance(r.Context())
	if err != nil {
		return page, err
	}
	page.UserTheme = page.Instance.Theme
	if userID, _, ok, err := s.sessionUser(r); err != nil {
		return page, err
	} else if ok {
		user, err := s.store.UserByID(r.Context(), userID)
		if err != nil {
			return page, err
		}
		page.UserTheme, page.UserAccentHue = user.Theme, user.AccentHue
		page.UserCustomHue = !slices.Contains(accentSwatches, user.AccentHue)
	} else {
		page.UserAccentHue = page.Instance.AccentHue
		page.UserCustomHue = !slices.Contains(accentSwatches, page.UserAccentHue)
	}
	page.BackgroundVersion, err = s.store.InstanceImageVersion(r.Context(), store.ImageLoginBackground)
	if err != nil {
		return page, err
	}
	page.FaviconVersion, err = s.store.InstanceImageVersion(r.Context(), store.ImageInstanceFavicon)
	if err != nil {
		return page, err
	}
	page.LogoVersion, err = s.store.InstanceImageVersion(r.Context(), store.ImageInstanceLogo)
	return page, err
}

// faviconAddress returns where the install's favicon is served, with its
// version so that a new upload shows at once, or "" when there is none. A
// page still has to open when this cannot be read, so a failure is logged.
func (s *Server) faviconAddress(ctx context.Context) string {
	version, err := s.store.InstanceImageVersion(ctx, store.ImageInstanceFavicon)
	if err != nil {
		s.log.Error("read instance favicon", "error", err)
	}
	if version == 0 {
		return ""
	}
	return fmt.Sprintf("/favicon.ico?v=%d", version)
}

func (s *Server) projectFaviconAddress(ctx context.Context, slug string, images map[string]int64) string {
	if version := images[store.ImageFavicon]; version != 0 {
		return fmt.Sprintf("/s/%s/images/favicon?v=%d", slug, version)
	}
	return s.faviconAddress(ctx)
}

func (s *Server) handleSaveFavicon(w http.ResponseWriter, r *http.Request) {
	s.saveInstanceImage(w, r, store.ImageInstanceFavicon)
}

func (s *Server) handleSaveLogo(w http.ResponseWriter, r *http.Request) {
	s.saveInstanceImage(w, r, store.ImageInstanceLogo)
}

// saveInstanceImage stores or removes the install's favicon or logo from the
// appearance form whose file field and remove button are named after the kind.
func (s *Server) saveInstanceImage(w http.ResponseWriter, r *http.Request, kind string) {
	page, err := s.instancePage(r, "appearance")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := r.ParseMultipartForm(maxUploadBytes); err != nil {
		s.fail(w, r, err)
		return
	}
	data, contentType, problem, err := readUpload(r, kind, store.MaxImageBytes)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if problem != "" {
		page.Problems = map[string]string{kind: problem}
		s.render(w, r, http.StatusUnprocessableEntity, "appearance.html", page)
		return
	}
	if data != nil {
		err = s.store.SetInstanceImage(r.Context(), kind, contentType, data, s.now().UnixMilli())
	} else if r.PostForm.Get("remove_"+kind) == "on" {
		err = s.store.DeleteInstanceImage(r.Context(), kind)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/admin/appearance?saved=1", http.StatusSeeOther)
}

// handleInstanceFavicon serves the install's favicon. Browsers ask for this
// address on their own, so a status page without a favicon gets it too.
func (s *Server) handleInstanceFavicon(w http.ResponseWriter, r *http.Request) {
	contentType, data, err := s.store.InstanceImage(r.Context(), store.ImageInstanceFavicon)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeImage(w, r, contentType, data)
}

// logoVersion returns the version of the install's logo, or 0 when there is
// none. A page still opens without its logo, so a failed read is only logged.
func (s *Server) logoVersion(ctx context.Context) int64 {
	version, err := s.store.InstanceImageVersion(ctx, store.ImageInstanceLogo)
	if err != nil {
		s.log.Error("read instance logo", "error", err)
	}
	return version
}

// handleInstanceLogo serves the logo that the public list shows beside the site name.
func (s *Server) handleInstanceLogo(w http.ResponseWriter, r *http.Request) {
	contentType, data, err := s.store.InstanceImage(r.Context(), store.ImageInstanceLogo)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeImage(w, r, contentType, data)
}

// maxBackgroundUploadBytes caps the sign-in page form: one image at the size limit plus form overhead.
const maxBackgroundUploadBytes = store.MaxBackgroundBytes + 64<<10

func (s *Server) handleSaveSignInPage(w http.ResponseWriter, r *http.Request) {
	page, err := s.instancePage(r, "appearance")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := r.ParseMultipartForm(maxBackgroundUploadBytes); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); !ok {
			s.fail(w, r, err)
			return
		}
		page.Problems = map[string]string{"background": "use an image up to 2 MB."}
		s.render(w, r, http.StatusUnprocessableEntity, "appearance.html", page)
		return
	}
	problems := make(map[string]string)
	if r.PostForm.Has("theme") {
		page.Instance.Theme = choice(r.PostForm, "theme", themes, page.Instance.Theme, problems)
	}
	page.Instance.LoginLayout = choice(r.PostForm, "login_layout", store.LoginLayouts, page.Instance.LoginLayout, problems)
	page.Instance.LoginBackground = choice(r.PostForm, "login_background", store.LoginBackgrounds, page.Instance.LoginBackground, problems)
	data, contentType, problem, err := readUpload(r, "background", store.MaxBackgroundBytes)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	remove := data == nil && r.PostForm.Get("remove_background") == "on"
	hasImage := data != nil || (page.BackgroundVersion != 0 && !remove)
	switch {
	case problem != "":
		problems["background"] = problem
	case page.Instance.LoginBackground == "image" && !hasImage:
		problems["background"] = "choose an image to upload, or pick another background."
	}
	if len(problems) > 0 {
		page.Problems = problems
		s.render(w, r, http.StatusUnprocessableEntity, "appearance.html", page)
		return
	}
	if data != nil {
		err = s.store.SetInstanceImage(r.Context(), store.ImageLoginBackground, contentType, data, s.now().UnixMilli())
	} else if remove {
		err = s.store.DeleteInstanceImage(r.Context(), store.ImageLoginBackground)
	}
	if err == nil {
		err = s.store.SaveInstance(r.Context(), page.Instance)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/admin/appearance?saved=1", http.StatusSeeOther)
}

// handleSignInBackground serves the uploaded background of the sign-in page.
// It is public, because the page that shows it is.
func (s *Server) handleSignInBackground(w http.ResponseWriter, r *http.Request) {
	contentType, data, err := s.store.InstanceImage(r.Context(), store.ImageLoginBackground)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeImage(w, r, contentType, data)
}

// handleInstanceTheme serves the signed-in account's admin theme and accent,
// or the install's fallback look before sign-in, as a stylesheet.
func (s *Server) handleInstanceTheme(w http.ResponseWriter, r *http.Request) {
	instance, err := s.store.Instance(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	theme, accentHue := instance.Theme, instance.AccentHue
	if userID, _, ok, err := s.sessionUser(r); err != nil {
		s.fail(w, r, err)
		return
	} else if ok {
		user, err := s.store.UserByID(r.Context(), userID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		theme, accentHue = user.Theme, user.AccentHue
	}
	w.Header().Set("Vary", "Cookie")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	css := themeCSS(store.Project{Theme: theme, AccentHue: accentHue})
	if _, err := io.WriteString(w, css); err != nil {
		s.log.Error("write instance theme", "error", err)
	}
}

func (s *Server) handleAppearance(w http.ResponseWriter, r *http.Request) {
	page, err := s.instancePage(r, "appearance")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	s.render(w, r, http.StatusOK, "appearance.html", page)
}

// handleSaveUserAppearance updates the signed-in user's theme and accent.
func (s *Server) handleSaveUserAppearance(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	page, err := s.instancePage(r, "appearance")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	problems := make(map[string]string)
	page.UserTheme = choice(r.PostForm, "theme", themes, page.UserTheme, problems)
	if r.PostForm.Has("accent_hue") {
		page.UserAccentHue = formInt(r.PostForm, "accent_hue", 0, 360, problems)
		page.UserCustomHue = !slices.Contains(accentSwatches, page.UserAccentHue)
	}
	if len(problems) > 0 {
		page.Problems = problems
		w.Header().Set("Cache-Control", "no-store")
		s.render(w, r, http.StatusUnprocessableEntity, "appearance.html", page)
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
	if err := s.store.UpdateUserAppearance(r.Context(), userID, page.UserTheme, page.UserAccentHue); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, rolePath(r, "/appearance?saved=1"), http.StatusSeeOther)
}

// handleSaveSiteAppearance updates settings shared by the install's public pages.
func (s *Server) handleSaveSiteAppearance(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	page, err := s.instancePage(r, "appearance")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	problems := make(map[string]string)
	if r.PostForm.Has("accent_hue") {
		page.Instance.AccentHue = formInt(r.PostForm, "accent_hue", 0, 360, problems)
	}
	page.Instance.ListLayout = choice(r.PostForm, "list_layout", store.ListLayouts, page.Instance.ListLayout, problems)
	page.Instance.GraphFill = choice(r.PostForm, "graph_fill", store.GraphFills, page.Instance.GraphFill, problems)
	if len(problems) > 0 {
		page.Problems = problems
		w.Header().Set("Cache-Control", "no-store")
		s.render(w, r, http.StatusUnprocessableEntity, "appearance.html", page)
		return
	}
	if err := s.store.SaveInstance(r.Context(), page.Instance); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/admin/appearance?saved=1", http.StatusSeeOther)
}

func (s *Server) handleInstance(w http.ResponseWriter, r *http.Request) {
	page, err := s.instancePage(r, "instance")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.renderInstance(w, r, http.StatusOK, page)
}

func (s *Server) renderInstance(w http.ResponseWriter, r *http.Request, status int, page instancePage) {
	facts, err := s.store.InstanceFacts(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	email := "not set up. start uppies with -smtp-addr and -smtp-from."
	if s.mailer != nil {
		email = "sent through " + s.mailer.Addr + " as " + s.mailer.From
	}
	uptime := max(0, s.now().Sub(s.startedAt)).Truncate(time.Second)
	page.Facts = []figure{
		{Label: "server uptime", Value: uptime.String()},
		{Label: "server timezone", Value: systemZoneName()},
		{Label: "runtime", Value: runtime.Version() + " · " + runtime.GOOS + "/" + runtime.GOARCH},
		{Label: "database", Value: fmt.Sprintf("%s · schema %d", s.store.Backend(), facts.Schema)},
		{Label: "status pages", Value: strconv.Itoa(facts.StatusPages)},
		{Label: "monitors", Value: fmt.Sprintf("%d total, %d paused", facts.Monitors, facts.Paused)},
		{Label: "alert channels", Value: strconv.Itoa(facts.Channels)},
		{Label: "accounts", Value: strconv.Itoa(facts.Users)},
		{Label: "email alerts", Value: email},
	}
	page.ZoneName = instanceZone(page.Instance).Name
	page.Zones = zoneChoices(page.ZoneName, page.ZoneName)
	s.render(w, r, status, "instance.html", page)
}

func (s *Server) handleSaveInstance(w http.ResponseWriter, r *http.Request) {
	page, err := s.instancePage(r, "instance")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	page.Instance.Name = strings.TrimSpace(r.PostForm.Get("name"))
	page.Instance.PublicList = r.PostForm.Get("public_list") == "on"
	page.Problems = make(map[string]string)
	if page.Instance.Name == "" || len(page.Instance.Name) > 60 {
		page.Problems["name"] = "give the site a name of up to 60 bytes."
	}
	if r.PostForm.Has("public_url") {
		page.Instance.PublicURL = strings.TrimSpace(r.PostForm.Get("public_url"))
		if page.Instance.PublicURL != "" {
			origin, ok := parsePublicOrigin(page.Instance.PublicURL)
			if !ok || len(page.Instance.PublicURL) > 2048 {
				page.Problems["public_url"] = "enter an http or https url with a host and optional port, for example https://status.example.com. leave out paths, queries and fragments."
			} else {
				page.Instance.PublicURL = origin.String()
			}
		}
	}
	page.Instance.ListAnnouncement = announcementText(r.PostForm, "list_announcement", page.Instance.ListAnnouncement, page.Problems)
	page.Instance.ListAnnouncementColor = choice(r.PostForm, "list_announcement_color", announcementColors, page.Instance.ListAnnouncementColor, page.Problems)
	if r.PostForm.Has("list_footer_text") {
		footer := strings.TrimSpace(r.PostForm.Get("list_footer_text"))
		if !utf8.ValidString(footer) || apiText("list_footer_text", footer, 0, 500) != nil {
			page.Problems["list_footer_text"] = "use up to 500 characters."
		}
		page.Instance.ListFooterText = footer
	}
	if r.PostForm.Has("list_show_powered_by") {
		page.Instance.ListShowPoweredBy = r.PostForm.Get("list_show_powered_by") == "on"
	}
	if r.PostForm.Has("timezone") {
		name := strings.TrimSpace(r.PostForm.Get("timezone"))
		if _, ok := loadZone(name); ok {
			page.Instance.Timezone = name
		} else {
			page.Problems["timezone"] = "choose a timezone."
		}
	}
	if r.PostForm.Has("nav_links") {
		page.Instance.NavLinks = strings.TrimSpace(r.PostForm.Get("nav_links"))
		if len(page.Instance.NavLinks) > 2000 {
			page.Problems["nav_links"] = "use up to 2,000 bytes for navbar links."
		} else if _, problem := parseNavLinks(page.Instance.NavLinks); problem != "" {
			page.Problems["nav_links"] = problem
		}
	}
	if s.oidcAllowedDomainsOverride == "" && r.PostForm.Has("oidc_allowed_domains") {
		domains, err := normalizeOIDCAllowedDomains(r.PostForm.Get("oidc_allowed_domains"))
		if err != nil {
			page.Problems["oidc_allowed_domains"] = err.Error()
		} else {
			page.Instance.OIDCAllowedDomains = domains
		}
	}
	if len(page.Problems) > 0 {
		s.renderInstance(w, r, http.StatusUnprocessableEntity, page)
		return
	}
	if err := s.store.SaveInstance(r.Context(), page.Instance); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/admin/instance?saved=1", http.StatusSeeOther)
}
