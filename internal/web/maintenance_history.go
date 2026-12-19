package web

import (
	"cmp"
	"context"
	"slices"

	"uppies/internal/store"
)

type historyEntry struct {
	Incident       *incidentView
	Maintenance    *maintenanceView
	ProjectName    string
	ProjectHistory string
}

func (e historyEntry) cursor() store.IncidentCursor {
	if w := e.Maintenance; w != nil {
		return store.IncidentCursor{StartedAtMs: w.StartsAtMs, ID: w.ID, Maintenance: true}
	}
	return store.IncidentCursor{StartedAtMs: e.Incident.StartedAtMs, ID: e.Incident.ID}
}

func historyEntries(incidents []incidentView, windows []store.MaintenanceWindow) []historyEntry {
	entries := make([]historyEntry, 0, len(incidents)+len(windows))
	for i := range incidents {
		entries = append(entries, historyEntry{Incident: &incidents[i]})
	}
	for _, w := range windows {
		entries = append(entries, historyEntry{Maintenance: &maintenanceView{MaintenanceWindow: w}})
	}
	// Both queries order ties by descending ID. Keep incidents first at a
	// shared start time to match the two cursor predicates.
	slices.SortStableFunc(entries, func(a, b historyEntry) int {
		return cmp.Compare(b.cursor().StartedAtMs, a.cursor().StartedAtMs)
	})
	return entries
}

func newMaintenanceView(w store.MaintenanceWindow, nowMs int64, names map[int64]string, updates []store.MaintenanceUpdate) maintenanceView {
	view := maintenanceView{MaintenanceWindow: w, Running: w.RunningAt(nowMs), Updates: updates}
	for _, id := range w.MonitorIDs {
		if name, placed := names[id]; placed {
			view.Affected = append(view.Affected, name)
		}
	}
	return view
}

func (s *Server) loadHistoryMaintenance(ctx context.Context, days []dayGroup, nowMs int64, names map[int64]map[int64]string) error {
	var windows []store.MaintenanceWindow
	var views []*maintenanceView
	for _, day := range days {
		for _, entry := range day.Entries {
			if w := entry.Maintenance; w != nil {
				windows = append(windows, w.MaintenanceWindow)
				views = append(views, w)
			}
		}
	}
	updates, err := s.store.LoadMaintenanceDetails(ctx, windows)
	if err != nil {
		return err
	}
	for i, w := range windows {
		*views[i] = newMaintenanceView(w, nowMs, names[w.ProjectID], updates[w.ID])
	}
	return nil
}
