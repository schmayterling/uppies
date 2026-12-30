package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"uppies/internal/health"
	"uppies/internal/store"
)

func TestPageBadgesFollowStatusChanges(t *testing.T) {
	s := newSite(t)
	ctx := t.Context()
	now := time.Now().UnixMilli()
	page, err := s.store.CreateProject(ctx, "acme", "Acme", now)
	if err != nil {
		t.Fatal(err)
	}
	check := func(word, short string) {
		t.Helper()
		for path, label := range map[string]string{
			"/s/acme/badge.svg": "status: " + word,
			"/s/acme/88x31.svg": "Acme is " + short,
		} {
			code, image := s.get(t, s.anonymous, path)
			if code != http.StatusOK || !strings.Contains(image, `aria-label="`+label+`"`) {
				t.Errorf("%s: HTTP %d, want %q", path, code, label)
			}
		}
	}
	check("unknown", "wait")
	m := defaultMonitor()
	m.Name, m.Target = "api", "https://example.test"
	m.AutoCreateIncident = store.IncidentCreatePublish
	api, err := s.createShown(ctx, page, m, now)
	if err != nil {
		t.Fatal(err)
	}
	m.Name = "web"
	web, err := s.createShown(ctx, page, m, now)
	if err != nil {
		t.Fatal(err)
	}
	down := health.Step{Tracker: health.Tracker{Status: health.Down}, Change: health.WentDown}
	if err := s.store.RecordCheck(ctx, store.CheckResult{MonitorID: api, AtMs: now, Step: down}); err != nil {
		t.Fatal(err)
	}
	check("down", "down")
	up := health.Step{Tracker: health.Tracker{Status: health.Up}}
	if err := s.store.RecordCheck(ctx, store.CheckResult{MonitorID: web, AtMs: now, OK: true, Step: up}); err != nil {
		t.Fatal(err)
	}
	check("partly down", "down")
	if err := s.store.EditMonitor(ctx, api, func(m *store.Monitor) error {
		m.Paused = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check("incident", "warn")
	placements := []store.Placement{{MonitorID: api, ExcludeFromStatus: true}, {MonitorID: web}}
	if err := s.store.SetPlacements(ctx, page, placements); err != nil {
		t.Fatal(err)
	}
	check("up", "up")
	placements[0].ExcludeFromStatus = false
	if err := s.store.SetPlacements(ctx, page, placements); err != nil {
		t.Fatal(err)
	}
	check("incident", "warn")
	window := store.MaintenanceWindow{
		ProjectID: page, Title: "API work", StartsAtMs: now, UntilFurtherNotice: true, MonitorIDs: []int64{api},
	}
	if _, err := s.store.CreateMaintenanceWindow(ctx, window, now); err != nil {
		t.Fatal(err)
	}
	check("up", "up")
	placements[1].ExcludeFromStatus = true
	if err := s.store.SetPlacements(ctx, page, placements); err != nil {
		t.Fatal(err)
	}
	check("maintenance", "fix")
}

func TestPageUptimeBadgeUsesRequestedWindow(t *testing.T) {
	s := newSite(t)
	ctx := t.Context()
	today := store.DayStartMs(time.Now().UnixMilli())
	page, err := s.store.CreateProject(ctx, "acme", "Acme", today)
	if err != nil {
		t.Fatal(err)
	}
	m := defaultMonitor()
	m.Name, m.Target = "api", "https://example.test"
	id, err := s.createShown(ctx, page, m, today)
	if err != nil {
		t.Fatal(err)
	}
	for _, day := range []store.DayRollup{
		{DayStartMs: today - 8*dayMs, Checks: 1, Failures: 1, CoveredMs: 60000, DownMs: 60000},
		{DayStartMs: today, Checks: 1, CoveredMs: 60000},
	} {
		if err := s.store.ImportDailyRollup(ctx, id, day, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	for days, want := range map[int]string{7: "100%", 90: "50.00%"} {
		path := fmt.Sprintf("/s/acme/88x31.svg?show=uptime&days=%d", days)
		code, image := s.get(t, s.anonymous, path)
		label := fmt.Sprintf("uptime of Acme over %d days: %s", days, want)
		if code != http.StatusOK || !strings.Contains(image, label) {
			t.Errorf("%s: HTTP %d, want %q", path, code, label)
		}
	}
}

func BenchmarkPageBadge(b *testing.B) {
	ctx := b.Context()
	st, err := store.Open(ctx, filepath.Join(b.TempDir(), "badge.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := st.Close(); err != nil {
			b.Error(err)
		}
	})
	now := time.Now()
	s := &Server{store: st, now: func() time.Time { return now }}
	page, err := st.CreateProject(ctx, "acme", "Acme", now.UnixMilli())
	if err != nil {
		b.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/s/acme/badge.svg", nil)
	req.SetPathValue("slug", "acme")
	for i := 1; i <= 100; i++ {
		m := defaultMonitor()
		m.Name, m.Target = fmt.Sprint("api", i), "https://example.test"
		id, err := st.CreateMonitor(ctx, m, now.UnixMilli())
		if err != nil {
			b.Fatal(err)
		}
		if err := st.PlaceMonitor(ctx, page, id); err != nil {
			b.Fatal(err)
		}
		step := health.Step{Tracker: health.Tracker{Status: health.Up}}
		if err := st.RecordCheck(ctx, store.CheckResult{MonitorID: id, AtMs: now.UnixMilli(), OK: true, Step: step}); err != nil {
			b.Fatal(err)
		}
		for d := range 90 {
			day := store.DayRollup{DayStartMs: store.DayStartMs(now.UnixMilli()) - int64(d)*dayMs, Checks: 1440, CoveredMs: dayMs}
			if err := st.ImportDailyRollup(ctx, id, day, 72000, 100); err != nil {
				b.Fatal(err)
			}
		}
		if i == 10 || i == 100 {
			b.Run(fmt.Sprintf("%d-monitors", i), func(b *testing.B) {
				for b.Loop() {
					w := httptest.NewRecorder()
					s.handleBadge(w, req)
					if w.Code != http.StatusOK {
						b.Fatal(w.Code)
					}
				}
			})
		}
	}
}
