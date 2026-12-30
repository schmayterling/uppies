package web

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"uppies/internal/check"
	"uppies/internal/store"
)

const timelinePageSize = 50

var slugPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`)

// monitorRow is a monitor with its state in words, for admin tables.
type monitorRow struct {
	store.Monitor
	State string
	Word  string
}

// overviewDays is the length of the uptime bar in the overview table.
const overviewDays = 30

const recentEventCount = 10

// overviewRow is one monitor in the overview table.
type overviewRow struct {
	monitorRow
	// Pages are the status pages that show the monitor.
	Pages []store.Project
	Days  []dayCell
	// Uptime is the percentage alone, since the column heading already says what it is.
	Uptime string
}

// attentionItem is something the admin should look at now.
type attentionItem struct {
	State string
	Text  string
	Note  string
	Href  string
}

type overviewEvent struct {
	eventRow
	Project string
}

type dashboardPage struct {
	Chrome chrome
	// Counts of monitors by state, for the strip at the top.
	Up, Down, Paused, Waiting, Total int
	OpenIncidents                    int
	Attention                        []attentionItem
	Rows                             []overviewRow
	Events                           []overviewEvent
	HasProjects                      bool
}

// adminChrome builds the frame of an admin page: its title and the sidebar.
// A sidebar that cannot be loaded is logged and left empty, so the page
// itself still renders.
func (s *Server) adminChrome(r *http.Request, title string) chrome {
	sections := map[string]string{
		"/overview": "overview", "/admin/instance": "instance", "/admin/users": "users", "/admin/profile": "profile",
	}
	for _, prefix := range []string{"/admin", "/editor", "/viewer"} {
		sections[prefix+"/monitors"] = "monitors"
		sections[prefix+"/status-pages"] = "projects"
		sections[prefix+"/alerts"] = "alerts"
		sections[prefix+"/appearance"] = "appearance"
	}
	c := chrome{Title: title, Admin: true, Nav: nav{Section: sections[r.URL.Path]}, Favicon: s.faviconAddress(r.Context())}
	for _, prefix := range []string{"/admin", "/editor", "/viewer"} {
		if strings.HasPrefix(r.URL.Path, prefix+"/status-pages/") {
			c.Nav.Section = "projects"
		}
		if strings.HasPrefix(r.URL.Path, prefix+"/monitors/") {
			c.Nav.Section = "monitors"
		}
		if strings.HasPrefix(r.URL.Path, prefix+"/alerts/") {
			c.Nav.Section = "alerts"
		}
		if strings.HasPrefix(r.URL.Path, prefix+"/appearance/") {
			c.Nav.Section = "appearance"
		}
	}
	if strings.HasPrefix(r.URL.Path, "/admin/profile") ||
		strings.HasPrefix(r.URL.Path, "/editor/profile") ||
		strings.HasPrefix(r.URL.Path, "/viewer/profile") {
		c.Nav.Section = "profile"
	}
	if account, ok := requestAccount(r); ok {
		c.Role = account.user.Role
	} else if userID, _, ok, err := s.sessionUser(r); err != nil {
		s.log.Error("load signed-in user for navigation", "path", logPath(r), "error", err)
	} else if ok {
		if user, err := s.store.UserByID(r.Context(), userID); err != nil {
			s.log.Error("load role for navigation", "path", logPath(r), "error", err)
		} else {
			c.Role = user.Role
		}
	}
	c.RolePrefix = rolePrefix(c.Role)
	c.ProfilePath = c.RolePrefix + "/profile"
	instance, err := s.store.Instance(r.Context())
	if err != nil {
		s.log.Error("load instance settings", "path", logPath(r), "error", err)
	} else {
		c.Brand = instance.Name
	}
	c.Location = instanceZone(instance).Zone
	logos, err := s.store.LogoVersions(r.Context())
	if err != nil {
		s.log.Error("load sidebar logos", "path", logPath(r), "error", err)
	}
	projects, err := s.store.Projects(r.Context())
	if err != nil {
		s.log.Error("load sidebar projects", "path", logPath(r), "error", err)
		return c
	}
	monitors, err := s.store.PlacedMonitors(r.Context())
	if err != nil {
		s.log.Error("load sidebar monitors", "path", logPath(r), "error", err)
		return c
	}
	position := make(map[int64]int, len(projects))
	for i, p := range projects {
		position[p.ID] = i
		prefix := fmt.Sprintf("%s/status-pages/%d", c.RolePrefix, p.ID)
		current := r.URL.Path == prefix || strings.HasPrefix(r.URL.Path, prefix+"/")
		c.Nav.Projects = append(c.Nav.Projects, navProject{Project: p, State: stateNone, Current: current, LogoVersion: logos[p.ID]})
	}
	for _, m := range monitors {
		if m.ExcludeFromStatus {
			continue
		}
		entry := &c.Nav.Projects[position[m.ProjectID]]
		switch state, _ := componentState(m.Monitor); {
		case state == stateDown:
			entry.Down++
			entry.State = stateDown
		case state == stateOK && entry.State == stateNone:
			entry.State = stateOK
		}
	}
	return c
}

// plainMonitors drops the places from a status page's monitors.
func plainMonitors(placed []store.PlacedMonitor) []store.Monitor {
	monitors := make([]store.Monitor, len(placed))
	for i, p := range placed {
		monitors[i] = p.Monitor
	}
	return monitors
}

// pagesByMonitor maps each monitor to the status pages that show it, in the pages' order.
func (s *Server) pagesByMonitor(ctx context.Context) (map[int64][]store.Project, error) {
	projects, err := s.store.Projects(ctx)
	if err != nil {
		return nil, err
	}
	placed, err := s.store.PlacedMonitors(ctx)
	if err != nil {
		return nil, err
	}
	on := make(map[int64]map[int64]bool)
	for _, p := range placed {
		if on[p.MonitorID] == nil {
			on[p.MonitorID] = make(map[int64]bool)
		}
		on[p.MonitorID][p.ProjectID] = true
	}
	pages := make(map[int64][]store.Project, len(on))
	for monitorID, projectIDs := range on {
		for _, project := range projects {
			if projectIDs[project.ID] {
				pages[monitorID] = append(pages[monitorID], project)
			}
		}
	}
	return pages, nil
}

func (c chrome) CanViewMonitorDetails() bool {
	return c.Role == store.RoleAdmin || c.Role == store.RoleEditor
}

func monitorRows(monitors []store.Monitor) []monitorRow {
	rows := make([]monitorRow, 0, len(monitors))
	for _, m := range monitors {
		state, word := componentState(m)
		rows = append(rows, monitorRow{Monitor: m, State: state, Word: word})
	}
	return rows
}

// newOverviewRow adds the 30-day bar and the uptime figure to a monitor row.
func newOverviewRow(row monitorRow, pages []store.Project, rollups []store.DayRollup, todayStartMs int64) overviewRow {
	days, uptime := uptimeStrip(rollups, todayStartMs, overviewDays)
	return overviewRow{monitorRow: row, Pages: pages, Days: days, Uptime: strings.TrimSuffix(uptime, " uptime")}
}

func (s *Server) dashboard(r *http.Request) (dashboardPage, error) {
	ctx := r.Context()
	page := dashboardPage{Chrome: s.adminChrome(r, "overview")}
	projects, err := s.store.Projects(ctx)
	if err != nil {
		return page, err
	}
	monitors, err := s.store.Monitors(ctx)
	if err != nil {
		return page, err
	}
	todayStartMs := store.DayStartMs(s.now().UnixMilli())
	rollups, err := s.store.AllDailyRollups(ctx, todayStartMs-(overviewDays-1)*dayMs)
	if err != nil {
		return page, err
	}
	incidents, err := s.store.OpenIncidents(ctx)
	if err != nil {
		return page, err
	}
	events, err := s.store.RecentEvents(ctx, recentEventCount)
	if err != nil {
		return page, err
	}

	byID := make(map[int64]store.Project, len(projects))
	for _, p := range projects {
		byID[p.ID] = p
	}
	pages, err := s.pagesByMonitor(ctx)
	if err != nil {
		return page, err
	}
	page.HasProjects = len(projects) > 0
	page.Total = len(monitors)
	// An outage opens a draft incident. The two are one thing to look at, so
	// the draft is reached through its monitor's line and not listed again.
	draftOf := make(map[int64]int64)
	for _, in := range incidents {
		if in.Published {
			continue
		}
		for _, monitorID := range in.MonitorIDs {
			draftOf[monitorID] = in.ID
		}
	}
	listed := make(map[int64]bool)
	showDetails := page.Chrome.CanViewMonitorDetails()
	for _, row := range monitorRows(monitors) {
		switch {
		case row.Paused:
			page.Paused++
		case row.State == stateDown:
			page.Down++
			item := attentionItem{
				State: stateDown, Text: row.Name + " is down",
				Href: fmt.Sprintf("%s/monitors/%d", page.Chrome.RolePrefix, row.ID),
			}
			if draftID, drafted := draftOf[row.ID]; drafted {
				listed[draftID] = true
				item.Note = "unpublished incident draft"
				item.Href = fmt.Sprintf("/admin/incidents/%d", draftID)
			} else if showDetails {
				item.Note = row.LastError
			}
			page.Attention = append(page.Attention, item)
		case row.State == stateOK:
			page.Up++
		default:
			page.Waiting++
		}
		page.Rows = append(page.Rows, newOverviewRow(row, pages[row.ID], rollups[row.ID], todayStartMs))
	}
	for _, in := range incidents {
		if listed[in.ID] {
			continue
		}
		item := attentionItem{State: stateWarn, Text: in.Title, Href: fmt.Sprintf("/admin/incidents/%d", in.ID)}
		if in.Published {
			page.OpenIncidents++
			item.Note = "open incident, " + in.Status
		} else {
			item.Note = "unpublished incident draft"
		}
		page.Attention = append(page.Attention, item)
	}
	for _, e := range events {
		row := eventRow{Event: e, Word: eventWords[e.Kind]}
		page.Events = append(page.Events, overviewEvent{eventRow: row, Project: byID[e.ProjectID].Name})
	}
	return page, nil
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	page, err := s.dashboard(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "dashboard.html", page)
}

// projectsPage is the data of projects.html: every status page, in order.
type projectsPage struct {
	Chrome chrome
	Rows   []projectRow
	// Name and Slug hold the new-page form's values after a failed submit.
	Name, Slug string
	Problems   map[string]string
}

// projectRow is one status page in the list: its state in a word, and how many monitors it shows.
type projectRow struct {
	store.Project
	State       string
	Word        string
	Monitors    int
	LogoVersion int64
}

func (s *Server) projectsPage(r *http.Request) (projectsPage, error) {
	ctx := r.Context()
	page := projectsPage{Chrome: s.adminChrome(r, "status pages")}
	projects, err := s.store.Projects(ctx)
	if err != nil {
		return page, err
	}
	placed, err := s.store.PlacedMonitors(ctx)
	if err != nil {
		return page, err
	}
	logos, err := s.store.LogoVersions(ctx)
	if err != nil {
		return page, err
	}
	shown := make(map[int64][]store.Monitor)
	counts := make(map[int64]int)
	for _, m := range placed {
		counts[m.ProjectID]++
		if !m.ExcludeFromStatus {
			shown[m.ProjectID] = append(shown[m.ProjectID], m.Monitor)
		}
	}
	for _, p := range projects {
		state, _ := banner(shown[p.ID], 0)
		page.Rows = append(page.Rows, projectRow{
			Project: p, State: state, Word: indexWords[state], Monitors: counts[p.ID], LogoVersion: logos[p.ID],
		})
	}
	return page, nil
}

func (s *Server) handleProjects(w http.ResponseWriter, r *http.Request) {
	page, err := s.projectsPage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "projects.html", page)
}

// handleOrderProjects stores the order of the status pages. The form sends
// every page's id in the order they stand in.
func (s *Server) handleOrderProjects(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.SetProjectOrder(r.Context(), formIDs(r.PostForm["item"])); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, rolePath(r, "/status-pages"), http.StatusSeeOther)
}

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	slug := strings.TrimSpace(r.PostForm.Get("slug"))
	problems := make(map[string]string)
	if name == "" || len(name) > 120 {
		problems["name"] = "give the status page a name of up to 120 bytes."
	}
	if !slugPattern.MatchString(slug) {
		problems["slug"] = "use 1 to 64 lowercase letters, digits or hyphens. start and end with a letter or digit, for example my-product."
	}

	var id int64
	if len(problems) == 0 {
		var err error
		id, err = s.store.CreateProject(r.Context(), slug, name, s.now().UnixMilli())
		if errors.Is(err, store.ErrSlugTaken) {
			problems["slug"] = "another status page already uses this address."
		} else if err != nil {
			s.fail(w, r, err)
			return
		} else if err := s.useSystemZone(r, id); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if len(problems) > 0 {
		page, err := s.projectsPage(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		page.Name, page.Slug, page.Problems = name, slug, problems
		s.render(w, r, http.StatusUnprocessableEntity, "projects.html", page)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("%s/status-pages/%d", rolePrefixFromPath(r.URL.Path), id), http.StatusSeeOther)
}

// useSystemZone starts a new project in the server's own timezone, which is
// most likely the owner's. It can be changed in the project's settings.
func (s *Server) useSystemZone(r *http.Request, projectID int64) error {
	project, err := s.store.ProjectByID(r.Context(), projectID)
	if err != nil {
		return err
	}
	project.Timezone = systemZoneName()
	return s.store.UpdateProject(r.Context(), project)
}

type eventRow struct {
	store.Event
	Word string
}

type projectPage struct {
	Chrome  chrome
	Project store.Project
	// Monitors are the monitors the status page shows, in its order. Others
	// are the ones it could add.
	Monitors []editorRow
	// Groups are the same monitors sorted into the page's categories.
	Groups  []editorGroup
	Others  []store.Monitor
	Choices editorChoices
	// CustomHue is true when the accent is not one of the swatches.
	CustomHue bool
	Saved     bool
	Incidents []store.Incident
	Events    []eventRow
	// Maintenance holds the running and upcoming windows.
	Maintenance []store.MaintenanceWindow
	Zone        *time.Location
	// ZoneName names Zone, the install's default, for the maintenance form.
	ZoneName string
	// Window holds the new-window form's values after a failed submit.
	Window   maintenanceForm
	Problems map[string]string
	OlderID  int64 // id to page the timeline from, 0 when there is nothing older
}

var eventWords = map[string]string{
	"monitor_down":       "went down",
	"monitor_up":         "recovered",
	"incident_published": "incident published",
	"incident_update":    "incident update",
}

// maintenanceForm holds the new-window form as typed.
type maintenanceForm struct {
	Title              string
	Starts             string
	Ends               string
	UntilFurtherNotice bool
	MonitorIDs         []int64
}

// dateTimeLayout is what a datetime-local input submits.
const dateTimeLayout = "2006-01-02T15:04"

func (s *Server) handleProject(w http.ResponseWriter, r *http.Request) {
	page, err := s.projectPage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "project.html", page)
}

func (s *Server) handleCreateMaintenance(w http.ResponseWriter, r *http.Request) {
	page, err := s.projectPage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	form := maintenanceForm{
		Title:              strings.TrimSpace(r.PostForm.Get("title")),
		Starts:             r.PostForm.Get("starts"),
		Ends:               r.PostForm.Get("ends"),
		UntilFurtherNotice: r.PostForm.Get("until_further_notice") == "1",
	}
	problems := make(map[string]string)
	selected, err := apiIDs("monitor_ids", r.PostForm["monitor"])
	if err != nil {
		problems["monitor_ids"] = "choose monitors from this status page."
	}
	form.MonitorIDs = selected
	if apiText("title", form.Title, 1, 200) != nil {
		problems["title"] = "give the maintenance window a title of 1 to 200 characters."
	}
	starts, err := time.ParseInLocation(dateTimeLayout, form.Starts, page.Zone)
	if err != nil {
		problems["starts"] = "choose when it starts."
	}
	now := s.now()
	var ends time.Time
	if !form.UntilFurtherNotice {
		ends, err = time.ParseInLocation(dateTimeLayout, form.Ends, page.Zone)
		switch {
		case err != nil:
			problems["ends"] = "choose an end time or select until further notice."
		case !ends.After(starts):
			problems["ends"] = "the end must be after the start."
		case !ends.After(now):
			problems["ends"] = "choose an end time in the future."
		}
	}
	if len(problems) > 0 {
		page.Window, page.Problems = form, problems
		s.render(w, r, http.StatusUnprocessableEntity, "project.html", page)
		return
	}
	window := store.MaintenanceWindow{
		ProjectID: page.Project.ID, Title: form.Title, StartsAtMs: starts.UnixMilli(), EndsAtMs: ends.UnixMilli(),
		UntilFurtherNotice: form.UntilFurtherNotice, MonitorIDs: selected,
	}
	windowID, err := s.store.CreateMaintenanceWindow(r.Context(), window, now.UnixMilli())
	if errors.Is(err, store.ErrUnknownMonitor) {
		problems["monitor_ids"] = "choose monitors from this status page."
		page.Window, page.Problems = form, problems
		s.render(w, r, http.StatusUnprocessableEntity, "project.html", page)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.monitorsChanged()
	http.Redirect(w, r, fmt.Sprintf("%s/status-pages/%d/maintenance/%d", rolePrefixFromPath(r.URL.Path), page.Project.ID, windowID), http.StatusSeeOther)
}

func (s *Server) handleDeleteMaintenance(w http.ResponseWriter, r *http.Request) {
	id, windowID, err := maintenanceAdminIDs(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.DeleteMaintenanceWindow(r.Context(), id, windowID); err != nil {
		s.fail(w, r, err)
		return
	}
	s.monitorsChanged()
	http.Redirect(w, r, fmt.Sprintf("%s/status-pages/%d/maintenance", rolePrefixFromPath(r.URL.Path), id), http.StatusSeeOther)
}

func (s *Server) projectPage(r *http.Request) (projectPage, error) {
	ctx := r.Context()
	id, err := pathID(r)
	if err != nil {
		return projectPage{}, err
	}
	project, err := s.store.ProjectByID(ctx, id)
	if err != nil {
		return projectPage{}, err
	}
	monitors, err := s.store.MonitorsByProject(ctx, id)
	if err != nil {
		return projectPage{}, err
	}
	incidents, err := s.store.IncidentsByProject(ctx, id)
	if err != nil {
		return projectPage{}, err
	}
	windows, err := s.store.MaintenanceWindows(ctx, id, s.now().UnixMilli())
	if err != nil {
		return projectPage{}, err
	}
	choice := s.adminZone(ctx)
	// A missing or malformed "before" means the first page.
	beforeID, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	events, err := s.store.Events(ctx, id, max(beforeID, 0), timelinePageSize+1)
	if err != nil {
		return projectPage{}, err
	}

	todayStartMs := store.DayStartMs(s.now().UnixMilli())
	rollups, err := s.store.DailyRollups(ctx, id, todayStartMs-(overviewDays-1)*dayMs)
	if err != nil {
		return projectPage{}, err
	}
	var rows []editorRow
	shown := make(map[int64]bool, len(monitors))
	for i, row := range monitorRows(plainMonitors(monitors)) {
		shown[row.ID] = true
		rows = append(rows, editorRow{
			overviewRow: newOverviewRow(row, []store.Project{project}, rollups[row.ID], todayStartMs),
			Category:    monitors[i].Category,
			Display:     monitors[i].Display, GraphFill: monitors[i].GraphFill,
			ExcludeFromStatus: monitors[i].ExcludeFromStatus,
		})
	}
	categories, err := s.store.PageCategories(ctx, id)
	if err != nil {
		return projectPage{}, err
	}
	all, err := s.store.Monitors(ctx)
	if err != nil {
		return projectPage{}, err
	}
	others := slices.DeleteFunc(all, func(m store.Monitor) bool { return shown[m.ID] })

	page := projectPage{
		Chrome:      s.adminChrome(r, project.Name),
		Project:     project,
		Monitors:    rows,
		Groups:      editorGroups(categories, rows),
		Others:      others,
		Choices:     editorOptions,
		CustomHue:   !slices.Contains(accentSwatches, project.AccentHue),
		Saved:       r.URL.Query().Get("saved") == "1",
		Incidents:   incidents,
		Maintenance: windows,
		Zone:        choice.Zone,
		ZoneName:    choice.Name,
	}
	if len(events) > timelinePageSize {
		events = events[:timelinePageSize]
		page.OlderID = events[timelinePageSize-1].ID
	}
	showDetails := page.Chrome.CanViewMonitorDetails()
	for _, e := range events {
		if e.MonitorID.Valid && !showDetails {
			e.Detail = ""
		}
		page.Events = append(page.Events, eventRow{Event: e, Word: eventWords[e.Kind]})
	}
	return page, nil
}

func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.DeleteProject(r.Context(), id); err != nil {
		s.fail(w, r, err)
		return
	}
	s.monitorsChanged()
	http.Redirect(w, r, rolePath(r, "/status-pages"), http.StatusSeeOther)
}

// kindLabels names each monitor kind in the form.
var kindLabels = map[string]string{
	check.KindHTTP:      "http or https request",
	check.KindQUIC:      "quic",
	check.KindTCP:       "tcp port",
	check.KindSMTP:      "smtp",
	check.KindPostgres:  "postgresql",
	check.KindDNS:       "dns name",
	check.KindPing:      "ping",
	check.KindContainer: "docker or podman container",
	check.KindPush:      "push",
	check.KindGroup:     "group",
}

// displayLabels says what each status page display shows.
var displayLabels = map[string]string{
	"bars":    "daily uptime bars",
	"latency": "response time line",
	"summary": "three uptime figures",
	"minimal": "name and state only",
}

// kindIcons and channelIcons name the icon in static/icons.svg for each kind.
var kindIcons = map[string]string{
	check.KindHTTP: "globe", check.KindTCP: "plug", check.KindDNS: "network",
	check.KindPing: "activity", check.KindPush: "timer", check.KindQUIC: "network",
	check.KindSMTP: "mail", check.KindPostgres: "plug", check.KindGroup: "folder", check.KindContainer: "server",
}

var channelIcons = map[string]string{"webhook": "webhook", "discord": "discord", "slack": "hash", "email": "mail"}

func (s *Server) handlePush(w http.ResponseWriter, r *http.Request) {
	err := s.store.RecordPush(r.Context(), r.PathValue("token"), s.now().UnixMilli())
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// pushURL builds the address a push monitor's job must request.
func (s *Server) pushURL(r *http.Request, m store.Monitor) string {
	if m.PushToken == "" {
		return ""
	}
	scheme := "http"
	if s.isHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host + "/push/" + m.PushToken
}

// formInt reads a whole number in [low, high] from a form field.
func formInt(form url.Values, field string, low, high int, problems map[string]string) int {
	n, err := strconv.Atoi(strings.TrimSpace(form.Get(field)))
	if err != nil || n < low || n > high {
		problems[field] = fmt.Sprintf("enter a whole number from %d to %d.", low, high)
		return 0
	}
	return n
}

// parseMonitorForm reads the monitor form into m and returns what is wrong
// with it, keyed by field name. The ranges match the constraints in the schema.
func parseMonitorForm(form url.Values, m store.Monitor) (store.Monitor, map[string]string) {
	problems := make(map[string]string)
	m.Name = strings.TrimSpace(form.Get("name"))
	m.Kind = form.Get("kind")
	oldTarget, oldProxy := m.Target, m.SOCKSProxy
	m.Target = strings.TrimSpace(form.Get("target"))
	m.Keyword = form.Get("keyword")
	m.IgnoreTLSErrors = form.Get("ignore_tls_errors") == "on"
	m.DANE = form.Get("dane") == "on"
	if form.Has("http_method") {
		m.HTTPMethod = form.Get("http_method")
	}
	if form.Has("accepted_status_codes") {
		m.AcceptedStatusCodes = strings.TrimSpace(form.Get("accepted_status_codes"))
	}
	if form.Has("socks_proxy") {
		m.SOCKSProxy = strings.TrimSpace(form.Get("socks_proxy"))
	} else if m.Target != oldTarget {
		m.SOCKSProxy = ""
	}
	if form.Has("http_headers") {
		m.HTTPHeaders = strings.TrimSpace(form.Get("http_headers"))
	} else if m.Target != oldTarget || m.SOCKSProxy != oldProxy {
		m.HTTPHeaders = ""
	}
	m.Paused = form.Get("paused") == "on"
	if form.Has("tags") {
		m.Tags = strings.Join(monitorTags(form.Get("tags")), ", ")
		if utf8.RuneCountInString(m.Tags) > 1000 {
			problems["tags"] = "keep the tags to 1000 characters in total."
		}
	}

	if m.Name == "" || len(m.Name) > 120 {
		problems["name"] = "give the monitor a name of up to 120 bytes."
	}
	if len(m.Target) > 2048 {
		problems["target"] = "use up to 2,048 bytes for the target."
	} else if err := check.ValidateTarget(m.Kind, m.Target); err != nil {
		problems["target"] = err.Error() + "."
	}
	if !check.CanIgnoreTLSErrors(m.Kind) {
		m.IgnoreTLSErrors = false
	}
	if m.Kind != check.KindHTTP {
		m.Keyword = ""
		m.HTTPMethod = http.MethodGet
		m.AcceptedStatusCodes = ""
		m.HTTPHeaders = ""
		m.SOCKSProxy = ""
		m.DANE = false
	}
	if m.DANE {
		if err := check.ValidateDANE(m.Target, m.IgnoreTLSErrors); err != nil {
			problems["dane"] = err.Error() + "."
		}
	}
	if _, err := check.ParseSOCKSProxy(m.SOCKSProxy); err != nil {
		problems["socks_proxy"] = err.Error() + "."
	}
	headers, err := check.ParseHTTPHeaders(m.HTTPHeaders)
	if err != nil {
		problems["http_headers"] = err.Error() + "."
	} else if len(headers) == 0 {
		m.HTTPHeaders = ""
	}
	if err := check.ValidateHTTPStatusCodes(m.AcceptedStatusCodes); err != nil {
		problems["accepted_status_codes"] = err.Error() + "."
	}
	if !slices.Contains(check.HTTPMethods, m.HTTPMethod) {
		problems["http_method"] = "choose GET or HEAD."
	}
	if m.HTTPMethod == http.MethodHead && m.Keyword != "" {
		problems["keyword"] = "use GET or clear the keyword. HEAD responses have no body to search."
	}
	m.GroupRule, m.MemberIDs = store.GroupAnyDown, nil
	if m.Kind == check.KindGroup {
		m.GroupRule = form.Get("group_rule")
		if !slices.Contains(store.GroupRules, m.GroupRule) {
			problems["group_rule"] = "choose when the group is down."
		}
		m.MemberIDs = formIDs(form["member"])
		slices.Sort(m.MemberIDs)
		m.MemberIDs = slices.Compact(m.MemberIDs)
	}
	if m.Kind == check.KindPush || m.Kind == check.KindGroup {
		// The schema wants a target. Push and group monitors have none, so they store their kind.
		m.Target = m.Kind
		delete(problems, "target")
	}
	if m.Kind == check.KindPush {
		// Mint only when there is no live credential: a stored hash
		// means the existing token must survive edits untouched
		// (AUTH-18); regeneration is an explicit action.
		if m.PushToken == "" && m.PushTokenHash == "" {
			m.PushToken = rand.Text()
		}
	} else {
		m.PushToken = ""
		m.PushTokenHash = ""
	}
	m.IntervalS = formInt(form, "interval_s", 20, 86400, problems)
	timeoutS := formInt(form, "timeout_s", 1, 60, problems)
	m.TimeoutMs = timeoutS * 1000
	m.Retries = formInt(form, "retries", 0, 10, problems)
	m.RetryIntervalS = formInt(form, "retry_interval_s", 1, 3600, problems)
	m.RecoveryChecks = formInt(form, "recovery_checks", 1, 10, problems)
	if form.Has("auto_create_incident") {
		value := form.Get("auto_create_incident")
		if slices.Contains(store.IncidentCreateModes, value) {
			m.AutoCreateIncident = value
		} else {
			problems["auto_create_incident"] = "choose what happens when the monitor goes down."
		}
	}
	if form.Has("auto_resolve_incident") {
		value := form.Get("auto_resolve_incident")
		if slices.Contains(store.IncidentResolveModes, value) {
			m.AutoResolveIncident = value
		} else {
			problems["auto_resolve_incident"] = "choose what happens when the monitor recovers."
		}
	}
	return m, problems
}

const incidentUpdateTitleLimit = 200

type incidentFormPage struct {
	Chrome   chrome
	Project  store.Project
	Monitors []store.Monitor
	Incident store.Incident
	Update   store.IncidentUpdate
	Statuses []string
	Impacts  []string
	Problems map[string]string
}

func (s *Server) incidentForm(r *http.Request) (incidentFormPage, error) {
	page := incidentFormPage{
		Chrome:   s.adminChrome(r, "new incident"),
		Statuses: store.IncidentStatuses,
		Impacts:  store.IncidentImpacts,
		Incident: store.Incident{Impact: "minor", Status: "investigating"},
	}
	id, err := pathID(r)
	if err != nil {
		return page, err
	}
	page.Project, err = s.store.ProjectByID(r.Context(), id)
	if err != nil {
		return page, err
	}
	placed, err := s.store.MonitorsByProject(r.Context(), id)
	page.Monitors = plainMonitors(placed)
	return page, err
}

func (s *Server) handleNewIncidentForm(w http.ResponseWriter, r *http.Request) {
	page, err := s.incidentForm(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "incident_new.html", page)
}

func (s *Server) handleCreateIncident(w http.ResponseWriter, r *http.Request) {
	page, err := s.incidentForm(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	form := r.PostForm
	now := s.now().UnixMilli()
	in := store.Incident{
		ProjectID:   page.Project.ID,
		Title:       strings.TrimSpace(form.Get("title")),
		Impact:      form.Get("impact"),
		Status:      form.Get("status"),
		Published:   form.Get("action") == "publish",
		StartedAtMs: now,
	}
	update := store.IncidentUpdate{
		Title: strings.TrimSpace(form.Get("update_title")),
		Body:  strings.TrimSpace(form.Get("message")),
	}

	problems := make(map[string]string)
	monitorIDs, err := apiIDs("monitor_ids", form["monitor"])
	if err != nil {
		problems["monitor_ids"] = "choose monitors from this status page."
	}
	in.MonitorIDs = monitorIDs
	if in.Title == "" || len(in.Title) > 200 {
		problems["title"] = "give the incident a title of up to 200 bytes."
	}
	if !slices.Contains(store.IncidentImpacts, in.Impact) {
		problems["impact"] = "choose an impact."
	}
	if !slices.Contains(store.IncidentStatuses, in.Status) {
		problems["status"] = "choose a status."
	}
	if apiText("update_title", update.Title, 0, incidentUpdateTitleLimit) != nil {
		problems["update_title"] = "use up to 200 characters for the update title."
	}
	if update.Body == "" || len(update.Body) > 5000 {
		problems["message"] = "write a first update of up to 5,000 bytes."
	}
	if len(problems) > 0 {
		page.Incident, page.Update, page.Problems = in, update, problems
		s.render(w, r, http.StatusUnprocessableEntity, "incident_new.html", page)
		return
	}
	id, err := s.store.CreateIncident(r.Context(), in, update, now)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/admin/incidents/%d", id), http.StatusSeeOther)
}

type incidentPage struct {
	Chrome   chrome
	Project  store.Project
	Incident store.Incident
	Affected []string
	Statuses []string
	Update   store.IncidentUpdate
	Problems map[string]string
	// Editing is the ID of the update whose edit form failed, with what was
	// typed in EditDraft and its problems in EditProblems.
	Editing      int64
	EditDraft    store.IncidentUpdate
	EditProblems map[string]string
}

func (s *Server) incidentPage(r *http.Request) (incidentPage, error) {
	page := incidentPage{Statuses: store.IncidentStatuses}
	id, err := pathID(r)
	if err != nil {
		return page, err
	}
	page.Incident, err = s.store.Incident(r.Context(), id)
	if err != nil {
		return page, err
	}
	page.Chrome = s.adminChrome(r, page.Incident.Title)
	page.Update.Status = page.Incident.Status
	page.Project, err = s.store.ProjectByID(r.Context(), page.Incident.ProjectID)
	if err != nil {
		return page, err
	}
	monitors, err := s.store.MonitorsByProject(r.Context(), page.Project.ID)
	if err != nil {
		return page, err
	}
	for _, m := range monitors {
		if slices.Contains(page.Incident.MonitorIDs, m.ID) {
			page.Affected = append(page.Affected, m.Name)
		}
	}
	return page, nil
}

func (s *Server) handleIncident(w http.ResponseWriter, r *http.Request) {
	page, err := s.incidentPage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "incident.html", page)
}

func (s *Server) handleAddIncidentUpdate(w http.ResponseWriter, r *http.Request) {
	page, err := s.incidentPage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	update := store.IncidentUpdate{
		Status: r.PostForm.Get("status"),
		Title:  strings.TrimSpace(r.PostForm.Get("update_title")),
		Body:   strings.TrimSpace(r.PostForm.Get("message")),
		AtMs:   s.now().UnixMilli(),
	}
	problems := make(map[string]string)
	if !slices.Contains(store.IncidentStatuses, update.Status) {
		problems["status"] = "choose a status."
	}
	if apiText("update_title", update.Title, 0, incidentUpdateTitleLimit) != nil {
		problems["update_title"] = "use up to 200 characters for the update title."
	}
	if update.Body == "" || len(update.Body) > 5000 {
		problems["message"] = "write an update of up to 5,000 bytes."
	}
	if len(problems) > 0 {
		page.Update, page.Problems = update, problems
		s.render(w, r, http.StatusUnprocessableEntity, "incident.html", page)
		return
	}
	if err := s.store.AddIncidentUpdate(r.Context(), page.Incident.ID, update); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/admin/incidents/%d", page.Incident.ID), http.StatusSeeOther)
}

// handleEditIncidentUpdate saves a new title and text for an earlier update.
func (s *Server) handleEditIncidentUpdate(w http.ResponseWriter, r *http.Request) {
	page, err := s.incidentPage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	updateID, err := strconv.ParseInt(r.PathValue("update"), 10, 64)
	if err != nil {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, err)
		return
	}
	draft := store.IncidentUpdate{
		ID:    updateID,
		Title: strings.TrimSpace(r.PostForm.Get("update_title")),
		Body:  strings.TrimSpace(r.PostForm.Get("message")),
	}
	problems := make(map[string]string)
	if apiText("update_title", draft.Title, 0, incidentUpdateTitleLimit) != nil {
		problems["update_title"] = "use up to 200 characters for the update title."
	}
	if draft.Body == "" || len(draft.Body) > 5000 {
		problems["message"] = "write an update of up to 5,000 bytes."
	}
	if len(problems) > 0 {
		page.Editing, page.EditDraft, page.EditProblems = updateID, draft, problems
		s.render(w, r, http.StatusUnprocessableEntity, "incident.html", page)
		return
	}
	if err := s.store.EditIncidentUpdate(r.Context(), page.Incident.ID, updateID, draft.Title, draft.Body); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/admin/incidents/%d", page.Incident.ID), http.StatusSeeOther)
}

func (s *Server) handlePublishIncident(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if _, err := s.store.Incident(r.Context(), id); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.PublishIncident(r.Context(), id, s.now().UnixMilli()); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/admin/incidents/%d", id), http.StatusSeeOther)
}

func (s *Server) handleDeleteIncident(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	in, err := s.store.Incident(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	prefix, err := s.sessionRolePrefix(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.DeleteIncident(r.Context(), id); err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("%s/status-pages/%d", prefix, in.ProjectID), http.StatusSeeOther)
}
