package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"uppies/internal/store"
)

// recentDays is how many days the status page lists one by one.
const recentDays = 7

// dayGroup lists the incidents and maintenance that started on one day.
type dayGroup struct {
	Date string
	// Ago says how long ago the day was, such as "today" or "16 days ago".
	Ago     string
	Entries []historyEntry
	// Level is the worst impact of the day's incidents, 0 for a quiet day.
	Level int
	// QuietDays is set on a group that stands for a run of days without
	// incidents: how many days it covers. Date then names the whole run.
	QuietDays int
}

// mergeQuietRuns folds each run of consecutive quiet days into one group,
// so that a calm month reads as one line and not as thirty. The groups must
// be newest first, as the lists build them.
func mergeQuietRuns(groups []dayGroup) []dayGroup {
	var merged []dayGroup
	for _, g := range groups {
		last := len(merged) - 1
		if len(g.Entries) > 0 || last < 0 || merged[last].QuietDays == 0 {
			if len(g.Entries) == 0 {
				g.QuietDays = 1
			}
			merged = append(merged, g)
			continue
		}
		run := &merged[last]
		run.QuietDays++
		// The run started as its newest day. Each older day moves its start back.
		newest := run.Date
		if before, _, found := strings.Cut(run.Date, " to "); found {
			newest = run.Date[len(before)+len(" to "):]
		}
		run.Date = g.Date + " to " + newest
	}
	for i := range merged {
		merged[i].Date = shortRange(merged[i].Date)
	}
	return merged
}

// shortRange names the year of a run of days once when both ends share it:
// "sep 15 to oct 13, 2026". A run across new year keeps both years.
func shortRange(run string) string {
	oldest, newest, found := strings.Cut(run, " to ")
	if !found {
		return run
	}
	_, year, _ := strings.Cut(newest, ", ")
	return strings.TrimSuffix(oldest, ", "+year) + " to " + newest
}

// agoLabel says how long ago a day was, in the largest unit that fits.
func agoLabel(daysAgo int) string {
	switch {
	case daysAgo <= 0:
		return "today"
	case daysAgo == 1:
		return "yesterday"
	case daysAgo < 60:
		return fmt.Sprintf("%d days ago", daysAgo)
	case daysAgo < 730:
		return fmt.Sprintf("%d months ago", daysAgo/30)
	default:
		return fmt.Sprintf("%d years ago", daysAgo/365)
	}
}

func worstLevel(entries []historyEntry) int {
	level := 0
	for _, entry := range entries {
		if in := entry.Incident; in != nil {
			level = max(level, impactLevels[in.Impact])
		}
	}
	return level
}

// The query selects a project year. Keep visitor dates that cross New Year
// in the nearest calendar cell, even when the two zones are 26 hours apart.
func historyDay(at time.Time, zone *time.Location) time.Time {
	local := at.In(zone)
	year := at.Year()
	if local.Year() < year {
		return time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC)
	}
	if local.Year() > year {
		return time.Date(year, time.December, 31, 0, 0, 0, 0, time.UTC)
	}
	return local
}

func entriesByDay(entries []historyEntry, yearZone, zone *time.Location) map[string][]historyEntry {
	byDay := make(map[string][]historyEntry)
	for _, entry := range entries {
		start := time.UnixMilli(entry.cursor().StartedAtMs).In(yearZone)
		label := dayLabel(historyDay(start, zone))
		byDay[label] = append(byDay[label], entry)
	}
	return byDay
}

func yearDayGroups(entries []historyEntry, year int, now time.Time, zone *time.Location, hideQuiet bool) []dayGroup {
	byDay := entriesByDay(entries, now.Location(), zone)
	// Dates are stepped in UTC, where every calendar date exists. In the
	// visitor's zone a date can be missing: Samoa skipped 30 December 2011,
	// so a day back from the 31st landed on the 31st again, forever (issue 4).
	today := calendarDate(historyDay(now, zone))
	day := time.Date(year, time.December, 31, 0, 0, 0, 0, time.UTC)
	if day.After(today) {
		day = today
	}
	var groups []dayGroup
	for ; day.Year() == year; day = day.AddDate(0, 0, -1) {
		label := dayLabel(day)
		found := byDay[label]
		if hideQuiet && len(found) == 0 {
			continue
		}
		daysAgo := int(today.Sub(day).Hours() / 24)
		groups = append(groups, dayGroup{Date: label, Ago: agoLabel(daysAgo), Entries: found, Level: worstLevel(found)})
	}
	return mergeQuietRuns(groups)
}

// heatCell is one day of the incident map. Level is 0 for a day without
// incidents, then 1, 2 and 3 for the worst impact that day.
type heatCell struct {
	Maintenance bool
	Level       int
	Tip         string
	// Blank marks a cell outside the year. It keeps the grid's shape.
	Blank bool
	// Future marks a day of the year that has not happened yet. It is drawn as an outline.
	Future bool
}

type historyPage struct {
	Chrome   chrome
	Project  store.Project
	Zone     *time.Location
	Images   map[string]int64
	Year     int
	PrevYear int
	NextYear int // 0 when the page shows the current year
	Weeks    [][]heatCell
	// Months holds one label per week: the month's short name on the week in
	// which the month starts, and empty otherwise.
	Months           []string
	Total            int
	MaintenanceTotal int
	Days             []dayGroup
	// NavLinks are the project's own links for the bar at the top.
	NavLinks []navLink
	// TZ is the visitor's own timezone choice, empty when the project's zone is shown.
	TZ string
	// Page is the page of the timeline shown, from 1. Older and Newer are the
	// neighbouring pages, 0 when there is none.
	Page, Older, Newer int
}

var impactLevels = map[string]int{"minor": 1, "major": 2, "critical": 3}

// noonOf is noon on the day of t, in t's zone. Days compared at noon stay
// whole days apart across a clock change.
func noonOf(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 12, 0, 0, 0, t.Location())
}

// calendarDate is the date t falls on where it was read, as midnight UTC, so
// that stepping it by days never meets a date a timezone skipped.
func calendarDate(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// dayLabel names a day the way the lists show it, such as "nov 23, 2026".
func dayLabel(day time.Time) string {
	return strings.ToLower(day.Format("Jan 2, 2006"))
}

func recentDayGroups(entries []historyEntry, now time.Time, zone *time.Location) []dayGroup {
	byDay := entriesByDay(entries, zone, zone)
	groups := make([]dayGroup, 0, recentDays)
	today := calendarDate(now.In(zone))
	for daysAgo := range recentDays {
		label := dayLabel(today.AddDate(0, 0, -daysAgo))
		groups = append(groups, dayGroup{Date: label, Ago: agoLabel(daysAgo), Entries: byDay[label], Level: worstLevel(byDay[label])})
	}
	return mergeQuietRuns(groups)
}

type incidentDayTotal struct{ count, level, maintenance int }
type incidentDayTotals map[string]incidentDayTotal

func (totals incidentDayTotals) add(day time.Time, impact string) {
	key := day.Format(time.DateOnly)
	total := totals[key]
	total.count++
	total.level = max(total.level, impactLevels[impact])
	totals[key] = total
}

func (totals incidentDayTotals) addMaintenance(day time.Time) {
	key := day.Format(time.DateOnly)
	total := totals[key]
	total.maintenance++
	totals[key] = total
}

func incidentMap(incidents []store.Incident, windows []store.MaintenanceWindow, year int, now time.Time, zone *time.Location) [][]heatCell {
	totals := make(incidentDayTotals)
	for _, in := range incidents {
		start := time.UnixMilli(in.StartedAtMs).In(now.Location())
		totals.add(historyDay(start, zone), in.Impact)
	}
	for _, w := range windows {
		start := time.UnixMilli(w.StartsAtMs).In(now.Location())
		totals.addMaintenance(historyDay(start, zone))
	}
	return incidentCalendarWeeks(totals, year, now, zone)
}

func (t incidentDayTotal) description() string {
	var parts []string
	if t.count == 1 {
		parts = append(parts, "1 incident")
	} else if t.count > 1 {
		parts = append(parts, fmt.Sprintf("%d incidents", t.count))
	}
	if t.maintenance == 1 {
		parts = append(parts, "1 maintenance window")
	} else if t.maintenance > 1 {
		parts = append(parts, fmt.Sprintf("%d maintenance windows", t.maintenance))
	}
	if len(parts) == 0 {
		return "no incidents"
	}
	return strings.Join(parts, ", ")
}

// incidentCalendarWeeks builds one column per week, Sunday on top, one cell per day.
func incidentCalendarWeeks(totals incidentDayTotals, year int, now time.Time, zone *time.Location) [][]heatCell {
	// Dates are stepped in UTC, where every calendar date exists (see yearDayGroups).
	today := calendarDate(historyDay(now, zone))
	first := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC)
	last := time.Date(year, time.December, 31, 0, 0, 0, 0, time.UTC)
	day := first.AddDate(0, 0, -int(first.Weekday()))
	var weeks [][]heatCell
	for !day.After(last) {
		week := make([]heatCell, 0, 7)
		for range 7 {
			cell := heatCell{Blank: day.Year() != year, Future: day.Year() == year && day.After(today)}
			if !cell.Blank && !cell.Future {
				t := totals[day.Format(time.DateOnly)]
				cell.Level = t.level
				cell.Maintenance = t.maintenance > 0
				cell.Tip = dayLabel(day) + ": " + t.description()
			}
			week = append(week, cell)
			day = day.AddDate(0, 0, 1)
		}
		weeks = append(weeks, week)
	}
	return weeks
}

// timelinePerPage is how many entries of the history timeline one page shows.
const timelinePerPage = 20

// paginate cuts a list into pages of perPage and returns the requested page
// with the numbers of its neighbours, 0 for none. A page number outside the
// list gives the first page.
func paginate(groups []dayGroup, requested, perPage int) (shown []dayGroup, page, older, newer int) {
	pages := max((len(groups)+perPage-1)/perPage, 1)
	page = requested
	if page < 1 || page > pages {
		page = 1
	}
	start := (page - 1) * perPage
	shown = groups[min(start, len(groups)):min(start+perPage, len(groups))]
	if page < pages {
		older = page + 1
	}
	if page > 1 {
		newer = page - 1
	}
	return shown, page, older, newer
}

// monthLabels names the months above the year's grid, one entry per week
// column: the short name where a month begins, empty for the other weeks.
func monthLabels(year int, zone *time.Location) []string {
	first := time.Date(year, time.January, 1, 12, 0, 0, 0, zone)
	last := time.Date(year, time.December, 31, 12, 0, 0, 0, zone)
	var labels []string
	for week := first.AddDate(0, 0, -int(first.Weekday())); !week.After(last); week = week.AddDate(0, 0, 7) {
		label := ""
		for offset := range 7 {
			day := week.AddDate(0, 0, offset)
			if day.Year() == year && day.Day() == 1 {
				label = strings.ToLower(day.Format("Jan"))
			}
		}
		labels = append(labels, label)
	}
	return labels
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	project, err := s.store.ProjectBySlug(ctx, r.PathValue("slug"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	instance, err := s.store.Instance(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	choice := visitorZone(r, instance)
	zone := choice.Zone
	// The page's own timezone still decides where its years begin and end.
	yearZone, ok := loadZone(project.Timezone)
	if !ok {
		yearZone = instanceZone(instance).Zone
	}
	now := s.now().In(yearZone)
	// An absent or impossible year means the current one.
	year, err := strconv.Atoi(r.URL.Query().Get("year"))
	if err != nil || year < 2000 || year > now.Year() {
		year = now.Year()
	}
	from := time.Date(year, time.January, 1, 0, 0, 0, 0, yearZone)
	end := from.AddDate(1, 0, 0).UnixMilli()
	incidents, err := s.store.PublishedIncidentHistory(ctx, project.ID, from.UnixMilli(), end)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	until := min(end, now.UnixMilli()+1)
	windows, err := s.store.PublicMaintenanceHistory(ctx, project.ID, from.UnixMilli(), until, store.IncidentCursor{}, 0)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	monitors, err := s.store.MonitorsByProject(ctx, project.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	images, err := s.store.ProjectImageVersions(ctx, project.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	names := make(map[int64]string, len(monitors))
	for _, m := range monitors {
		names[m.ID] = m.Name
	}
	views := make([]incidentView, 0, len(incidents))
	for _, in := range incidents {
		views = append(views, incidentView{Incident: in})
	}

	page := historyPage{
		Chrome: chrome{
			Title: project.Name + " incident history", Unbranded: !project.ShowPoweredBy,
			Favicon: s.projectFaviconAddress(ctx, project.Slug, images),
		},
		Project:          project,
		Zone:             zone,
		Images:           images,
		Year:             year,
		PrevYear:         year - 1,
		Weeks:            incidentMap(incidents, windows, year, now, zone),
		Months:           monthLabels(year, zone),
		Total:            len(incidents),
		MaintenanceTotal: len(windows),
	}
	if choice.Asked {
		page.TZ = choice.Name
	}
	page.Chrome.Zone = choice.Name
	// Saved links were checked when they were saved, so a problem here is not expected and shows none.
	page.NavLinks, _ = parseNavLinks(project.NavLinks)
	groups := yearDayGroups(historyEntries(views, windows), year, now, zone, project.HideQuietDays)
	// A missing or impossible page number means the first page.
	requested, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page.Days, page.Page, page.Older, page.Newer = paginate(groups, requested, timelinePerPage)
	var visible []*store.Incident
	for _, day := range page.Days {
		for _, entry := range day.Entries {
			if entry.Incident != nil {
				visible = append(visible, &entry.Incident.Incident)
			}
		}
	}
	if err := s.store.LoadIncidentDetails(ctx, visible); err != nil {
		s.fail(w, r, err)
		return
	}
	for _, day := range page.Days {
		for _, entry := range day.Entries {
			if view := entry.Incident; view != nil {
				*view = newIncidentView(view.Incident, names)
			}
		}
	}
	publicNames := map[int64]map[int64]string{project.ID: names}
	if err := s.loadHistoryMaintenance(ctx, page.Days, now.UnixMilli(), publicNames); err != nil {
		s.fail(w, r, err)
		return
	}
	if year < now.Year() {
		page.NextYear = year + 1
	}
	query := make(url.Values)
	if year != now.Year() {
		query.Set("year", strconv.Itoa(year))
		page.Chrome.Title += " " + strconv.Itoa(year)
	}
	if page.Page > 1 {
		query.Set("page", strconv.Itoa(page.Page))
		page.Chrome.Title += " · page " + strconv.Itoa(page.Page)
	}
	page.Chrome.Description = "Incident history and service updates for " + project.Name + "."
	origin := s.publicOrigin(r, instance.PublicURL)
	page.Chrome.BrandLink = navbarDestination(project, page.TZ, instance.PublicURL)
	page.Chrome.setPublicMetadata(projectURL(origin, project, "/history", query), project.Name, project.NoIndex)
	s.render(w, r, http.StatusOK, "history.html", page)
}

// newIncidentView names the monitors an incident affects, leaving out hidden ones.
func newIncidentView(in store.Incident, publicNames map[int64]string) incidentView {
	view := incidentView{Incident: in}
	for _, id := range in.MonitorIDs {
		if name, public := publicNames[id]; public {
			view.Affected = append(view.Affected, name)
		}
	}
	return view
}
