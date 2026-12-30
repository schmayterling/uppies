package store

import (
	"context"
	"maps"
	"slices"
)

const publicMaintenanceRange = "canceled_at_ms is null and starts_at_ms >= ? and starts_at_ms < ?"

// PublicMaintenanceHistory returns starts in [fromMs, toMs). Project history
// groups the entire year before paging. The global list pages by entry instead.
func (s *Store) PublicMaintenanceHistory(ctx context.Context, projectID, fromMs, toMs int64,
	before IncidentCursor, limit int) ([]MaintenanceWindow, error) {
	query := "select " + windowColumns + " from maintenance_windows where " + publicMaintenanceRange
	args := []any{fromMs, toMs}
	if projectID != 0 {
		query += " and project_id = ?"
		args = append(args, projectID)
	}
	if before.Maintenance {
		query += " and (starts_at_ms < ? or (starts_at_ms = ? and id < ?))"
		args = append(args, before.StartedAtMs, before.StartedAtMs, before.ID)
	} else if before.ID != 0 {
		query += " and starts_at_ms <= ?"
		args = append(args, before.StartedAtMs)
	}
	query += " order by starts_at_ms desc, id desc"
	if limit > 0 {
		query += " limit ?"
		args = append(args, limit)
	}
	return readMaintenanceSummaries(ctx, s.db, query, args...)
}

// RecentEndedMaintenance excludes live notices before limiting the project preview.
func (s *Store) RecentEndedMaintenance(ctx context.Context, projectID, fromMs, nowMs int64) ([]MaintenanceWindow, error) {
	return readMaintenanceSummaries(ctx, s.db, "select "+windowColumns+" from maintenance_windows where "+publicMaintenanceRange+`
		and project_id = ? and until_further_notice = 0 and ends_at_ms <= ?
		order by starts_at_ms desc, id desc limit ?`, fromMs, nowMs+1, projectID, nowMs, maxIncidentsPerPage)
}

// LoadMaintenanceDetails loads scope and recent updates only for visible windows.
func (s *Store) LoadMaintenanceDetails(ctx context.Context, windows []MaintenanceWindow) (map[int64][]MaintenanceUpdate, error) {
	updates := make(map[int64][]MaintenanceUpdate)
	for batch := range slices.Chunk(windows, maxIncidentsPerPage) {
		if err := loadMaintenanceScope(ctx, s.db, batch); err != nil {
			return nil, err
		}
		recent, err := s.RecentMaintenanceUpdates(ctx, batch)
		if err != nil {
			return nil, err
		}
		maps.Copy(updates, recent)
	}
	return updates, nil
}

// VisitMaintenanceStartsBetween keeps the global calendar independent of pagination.
func (s *Store) VisitMaintenanceStartsBetween(ctx context.Context, fromMs, toMs int64, visit func(int64)) error {
	rows, err := s.db.QueryContext(ctx, "select starts_at_ms from maintenance_windows where "+publicMaintenanceRange, fromMs, toMs)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var start int64
		if err := rows.Scan(&start); err != nil {
			return err
		}
		visit(start)
	}
	return rows.Err()
}
