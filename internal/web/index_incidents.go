package web

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"uppies/internal/store"
)

const (
	indexIncidentPreviewLimit = 5
	indexIncidentArchiveLimit = 20
)

type indexIncidentHistory struct {
	Days  []dayGroup
	Zone  *time.Location
	Older string
	TZ    string
}

func (h indexIncidentHistory) URL(year int, before string) string {
	query := make(url.Values)
	if year != 0 {
		query.Set("year", strconv.Itoa(year))
	}
	if before != "" {
		query.Set("before", before)
	}
	if h.TZ != "" {
		query.Set("tz", h.TZ)
	}
	if len(query) == 0 {
		return "/incidents"
	}
	return "/incidents?" + query.Encode()
}

type indexIncidentsArchivePage struct {
	indexSite
	IncidentHistory indexIncidentHistory
	Calendar        indexIncidentCalendar
	PrevYear        int
	NextYear        int
	FilterYear      int
	HasCursor       bool
}

type indexHistoryQuery struct {
	preview bool
	year    int
	before  store.IncidentCursor
}

func (s *Server) loadIndexIncidentPage(ctx context.Context, projects []store.Project, query indexHistoryQuery,
	now time.Time, choice zoneChoice) (indexIncidentHistory, error) {
	zone := choice.Zone
	history := indexIncidentHistory{Zone: zone}
	if choice.Asked {
		history.TZ = choice.Name
	}
	// Reserve space for both kinds on the homepage. Only the combined
	// archive needs an extra row to decide whether there is an older page.
	limit := indexIncidentArchiveLimit + 1
	if query.preview {
		limit = indexIncidentPreviewLimit
	}
	var incidents []store.PublishedIncidentSummary
	var err error
	fromMs, toMs := int64(math.MinInt64), now.UnixMilli()+1
	if query.year == 0 {
		incidents, err = s.store.PublishedIncidentSummaries(ctx, query.before, limit)
	} else {
		from := time.Date(query.year, time.January, 1, 0, 0, 0, 0, zone)
		fromMs = from.UnixMilli()
		end := from.AddDate(1, 0, 0).UnixMilli()
		toMs = min(toMs, end)
		incidents, err = s.store.PublishedIncidentSummariesBetween(ctx, query.before, fromMs, end, limit)
	}
	if err != nil {
		return history, err
	}
	windows, err := s.store.PublicMaintenanceHistory(ctx, 0, fromMs, toMs, query.before, limit)
	if err != nil || len(incidents)+len(windows) == 0 {
		return history, err
	}
	placed, err := s.store.PlacedMonitors(ctx)
	if err != nil {
		return history, err
	}
	publicNames := make(map[int64]map[int64]string)
	for _, m := range placed {
		if publicNames[m.ProjectID] == nil {
			publicNames[m.ProjectID] = make(map[int64]string)
		}
		publicNames[m.ProjectID][m.ID] = m.Name
	}
	type projectLink struct{ name, slug, timezone string }
	links := make(map[int64]projectLink)
	if len(windows) > 0 {
		for _, p := range projects {
			links[p.ID] = projectLink{p.Name, p.Slug, p.Timezone}
		}
	}
	views := make([]incidentView, 0, len(incidents))
	for _, in := range incidents {
		links[in.ProjectID] = projectLink{in.ProjectName, in.ProjectSlug, in.ProjectTimezone}
		views = append(views, newIncidentView(in.Incident, publicNames[in.ProjectID]))
	}
	entries := historyEntries(views, windows)
	if !query.preview && len(entries) > indexIncidentArchiveLimit {
		entries = entries[:indexIncidentArchiveLimit]
		history.Older = indexIncidentCursorValue(entries[len(entries)-1].cursor())
	}
	today := noonOf(now.In(zone))
	for _, entry := range entries {
		started := time.UnixMilli(entry.cursor().StartedAtMs).In(zone)
		date := dayLabel(started)
		if n := len(history.Days); n == 0 || history.Days[n-1].Date != date {
			// Both are noon, so rounding absorbs the hour a clock change adds or removes.
			daysAgo := int(math.Round(today.Sub(noonOf(started)).Hours() / 24))
			history.Days = append(history.Days, dayGroup{Date: date, Ago: agoLabel(daysAgo)})
		}
		day := &history.Days[len(history.Days)-1]
		var projectID int64
		if in := entry.Incident; in != nil {
			projectID = in.ProjectID
			day.Level = max(day.Level, impactLevels[in.Impact])
		} else {
			projectID = entry.Maintenance.ProjectID
		}
		if p, ok := links[projectID]; ok {
			projectYear := started.Year()
			if projectZone, ok := loadZone(p.timezone); ok {
				projectYear = started.In(projectZone).Year()
			}
			entry.ProjectName = p.name
			entry.ProjectHistory = fmt.Sprintf("/s/%s/history?year=%d", p.slug, projectYear)
			if history.TZ != "" {
				entry.ProjectHistory += "&tz=" + url.QueryEscape(history.TZ)
			}
		}
		day.Entries = append(day.Entries, entry)
	}
	return history, s.loadHistoryMaintenance(ctx, history.Days, now.UnixMilli(), publicNames)
}

func parseIndexIncidentCursor(raw string) store.IncidentCursor {
	startedAt, id, ok := strings.Cut(raw, ".")
	if !ok {
		return store.IncidentCursor{}
	}
	startedAtMs, timeErr := strconv.ParseInt(startedAt, 10, 64)
	id, maintenance := strings.CutPrefix(id, "m")
	incidentID, idErr := strconv.ParseInt(id, 10, 64)
	if timeErr != nil || idErr != nil || incidentID <= 0 {
		return store.IncidentCursor{}
	}
	return store.IncidentCursor{StartedAtMs: startedAtMs, ID: incidentID, Maintenance: maintenance}
}

func indexIncidentCursorValue(cursor store.IncidentCursor) string {
	if cursor.Maintenance {
		return fmt.Sprintf("%d.m%d", cursor.StartedAtMs, cursor.ID)
	}
	return fmt.Sprintf("%d.%d", cursor.StartedAtMs, cursor.ID)
}

func (s *Server) handleIndexIncidents(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	instance, err := s.store.Instance(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !instance.PublicList {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	exists, err := s.store.HasUsers(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !exists {
		http.Redirect(w, r, "/admin/setup", http.StatusSeeOther)
		return
	}

	choice := visitorZone(r, instance)
	now := s.now().In(choice.Zone)
	query := r.URL.Query()
	before := parseIndexIncidentCursor(query.Get("before"))
	year, _ := strconv.Atoi(query.Get("year"))
	if year < 2000 || year > now.Year() {
		year = 0
	}
	calendarYear := year
	if calendarYear == 0 {
		calendarYear = now.Year()
	}
	projects, err := s.store.Projects(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	filter := indexHistoryQuery{year: year, before: before}
	history, err := s.loadIndexIncidentPage(ctx, projects, filter, now, choice)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	calendar, err := s.loadIndexCalendar(ctx, calendarYear, now, choice.Zone)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.indexRows(ctx, projects, now.UnixMilli(), false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	state, _ := indexSummary(rows)
	page := indexIncidentsArchivePage{
		indexSite: s.newIndexSite(ctx, instance, state, instance.Name+" incident history",
			"incident history across the status pages for "+instance.Name+"."),
		IncidentHistory: history,
		Calendar:        calendar,
		FilterYear:      year,
		HasCursor:       before.ID != 0,
	}
	page.Chrome.Zone = choice.Name
	if calendarYear > 2000 {
		page.PrevYear = calendarYear - 1
	}
	if calendarYear < now.Year() {
		page.NextYear = calendarYear + 1
	}
	canonical := s.publicOrigin(r, instance.PublicURL)
	canonical.Path = "/incidents"
	params := make(url.Values)
	if page.FilterYear != 0 {
		params.Set("year", strconv.Itoa(year))
		page.Chrome.Title += " " + strconv.Itoa(year)
	}
	if page.HasCursor {
		params.Set("before", indexIncidentCursorValue(before))
	}
	canonical.RawQuery = params.Encode()
	page.Chrome.setPublicMetadata(canonical, instance.Name, false)
	s.render(w, r, http.StatusOK, "index_incidents_archive.html", page)
}
