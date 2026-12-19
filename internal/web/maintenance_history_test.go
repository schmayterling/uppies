package web

import (
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"uppies/internal/store"
)

func TestPublicMaintenanceHistory(t *testing.T) {
	ctx := t.Context()
	s := newSite(t)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, time.January, 5, 12, 0, 0, 0, time.UTC)
	server, err := New(s.store, slog.Default(), nil, nil)
	check(err)
	server.now = func() time.Time { return now }
	handler, err := server.Handler()
	check(err)
	get := func(path string) string {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, w.Code)
		}
		return w.Body.String()
	}
	id, err := s.store.CreateProject(ctx, "shop", "Shop & cart", 1)
	check(err)
	other, err := s.store.CreateProject(ctx, "mail", "Mail", 1)
	check(err)
	project, err := s.store.ProjectByID(ctx, id)
	check(err)
	project.Timezone = "Asia/Manila"
	project.HideQuietDays = true
	check(s.store.UpdateProject(ctx, project))
	m := defaultMonitor()
	m.Name, m.Target = "Card payments", "https://payments.example.test"
	visible, err := s.createShown(ctx, id, m, 1)
	check(err)
	m.Name = "Removed component"
	removed, err := s.createShown(ctx, id, m, 1)
	check(err)
	window := func(title string, start time.Time, open bool, monitors ...int64) int64 {
		t.Helper()
		w := store.MaintenanceWindow{ProjectID: id, Title: title, StartsAtMs: start.UnixMilli(),
			EndsAtMs: start.Add(time.Hour).UnixMilli(), UntilFurtherNotice: open, MonitorIDs: monitors}
		windowID, err := s.store.CreateMaintenanceWindow(ctx, w, 1)
		check(err)
		return windowID
	}
	start := now.Add(-36 * time.Hour)
	ended := window("Upgrade <cart>", start, false, visible, removed)
	check(s.store.AddMaintenanceUpdate(ctx, id, ended, "Cards are **back**.", start.UnixMilli()))
	check(s.store.SetPlacements(ctx, id, []store.Placement{{MonitorID: visible, Display: "bars"}}))
	window("Open work", now, true)
	window("Scheduled work", now.Add(time.Minute), false)
	canceled := window("Canceled work", start.Add(time.Hour), true)
	check(s.store.EndMaintenanceWindow(ctx, id, canceled, 1, true))
	window("Last year", start.AddDate(0, 0, -4), false)
	_, err = s.store.CreateIncident(ctx, store.Incident{
		ProjectID: other, Title: "Delayed mail", Impact: "major", Status: "resolved",
		StartedAtMs: start.Add(time.Minute).UnixMilli(), Published: true,
	}, store.IncidentUpdate{Body: "Delivered."}, now.UnixMilli())
	check(err)

	for _, path := range []string{"/", "/status-pages", "/incidents?year=2026", "/s/shop", "/s/shop/history?year=2026"} {
		t.Run(path, func(t *testing.T) {
			page := get(path)
			for _, want := range []string{"Upgrade &lt;cart&gt;", "Cards are <strong>back</strong>.", "Open work", "until further notice"} {
				if strings.Count(page, want) != 1 {
					t.Errorf("%s: wanted %q once", path, want)
				}
			}
			if !strings.Contains(page, "Card payments") || strings.Contains(page, "Removed component") ||
				strings.Contains(page, "Canceled work") || strings.Contains(page, "Upgrade <cart>") {
				t.Error("public history must use current placements, escape titles and omit cancellations")
			}
			if strings.Contains(page, "Scheduled work") != (path == "/s/shop") {
				t.Error("only the planned notice should show a future window")
			}
			if strings.Contains(page, "Delayed mail") == strings.HasPrefix(path, "/s/") {
				t.Error("only global history should include the other project's incident")
			}
		})
	}
	archive := get("/incidents?year=2026")
	if !strings.Contains(archive, "jan 4, 2026: 1 incident, 1 maintenance window") ||
		!strings.Contains(archive, "1 incident in 2026") || !strings.Contains(archive, `href="/s/shop/history?year=2026"`) ||
		strings.Contains(archive, "Last year") || strings.Index(archive, "Delayed mail") > strings.Index(archive, "Upgrade &lt;cart&gt;") {
		t.Error("mixed history must keep incident counts, project links, year filters and order")
	}
	shop := get("/s/shop/history?year=2026")
	if !strings.Contains(shop, "jan 4, 2026: 1 maintenance window") || !strings.Contains(shop, "0 incidents in 2026") ||
		!strings.Contains(shop, "2 maintenance windows") || strings.Contains(shop, "Last year") || strings.Contains(shop, "without incidents") {
		t.Error("maintenance-only days must survive hide-quiet-days without counting as incidents")
	}
	if !strings.Contains(get("/s/shop/history?year=2025"), "Last year") || strings.Contains(get("/s/mail/history"), "Open work") {
		t.Error("maintenance belongs only to the correct project and start year")
	}

	// A visitor in UTC still sees December when the project has entered January.
	window("New year rollover", time.Date(2025, 12, 31, 23, 0, 0, 0, time.UTC), false)
	rollover := get("/s/shop/history?year=2026&tz=UTC")
	if !strings.Contains(rollover, "New year rollover") || !strings.Contains(rollover, "jan 1, 2026: 1 maintenance window") ||
		!strings.Contains(rollover, "2025-12-31 23:00 utc") || strings.Contains(get("/s/shop/history?year=2025&tz=UTC"), "New year rollover") {
		t.Error("a new-year window must appear once in its project year with the visitor's timestamps")
	}
}

func TestMixedHistoryCursorTies(t *testing.T) {
	s := newSite(t)
	ctx := t.Context()
	start := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	id, err := s.store.CreateProject(ctx, "core", "Core", start)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		_, err := s.store.CreateIncident(ctx, store.Incident{ProjectID: id, Title: fmt.Sprintf("Outage %02d", i),
			Impact: "minor", Status: "resolved", Published: true, StartedAtMs: start}, store.IncidentUpdate{Body: "Back"}, start)
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := range 21 {
		_, err := s.store.CreateMaintenanceWindow(ctx, store.MaintenanceWindow{
			ProjectID: id, Title: fmt.Sprintf("Window %02d", i), StartsAtMs: start, EndsAtMs: start + 1,
		}, start)
		if err != nil {
			t.Fatal(err)
		}
	}
	_, preview := s.get(t, s.anonymous, "/")
	if strings.Count(preview, "<h4>Outage ") != 5 || strings.Count(preview, "<h4>Window ") != 5 {
		t.Error("neither kind of entry should crowd the other out of the homepage preview")
	}
	path := "/incidents?year=2025&tz=Asia%2FManila"
	for page, want := range []int{20, 20, 1} {
		status, body := s.get(t, s.anonymous, path)
		if status != http.StatusOK || strings.Count(body, "<article ") != want {
			t.Fatalf("page %d: got status %d, %d entries, want %d", page+1, status, strings.Count(body, "<article "), want)
		}
		if page == 1 && (strings.Contains(body, "Outage ") || !strings.Contains(body, "Window 01")) {
			t.Error("the incident boundary must retain all tied windows")
		}
		if page == 2 && !strings.Contains(body, "Window 00") {
			t.Error("the maintenance boundary must retain the last tied window")
		}
		_, after, older := strings.Cut(body, `href="/incidents?before=`)
		if older != (page < 2) {
			t.Fatalf("page %d: unexpected older link presence %t", page+1, older)
		}
		query, _, _ := strings.Cut(after, `"`)
		if older {
			path = "/incidents?before=" + html.UnescapeString(query)
			next, err := url.Parse(path)
			if err != nil || next.Query().Get("tz") != "Asia/Manila" || next.Query().Get("year") != "2025" {
				t.Fatalf("archive paging dropped the visitor's date filters: %s", path)
			}
		}
	}
}
