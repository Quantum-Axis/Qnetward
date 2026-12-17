package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

var (
	ErrMaintenanceNotFound = errors.New("maintenance window not found")
	ErrMaintenanceLimit    = errors.New("this workspace already has the most maintenance windows it can have")
)

const (
	maxMaintenanceWindows = 100
	// maintenanceKept is how long finished one-off windows stay listed.
	maintenanceKept = 90 * 24 * time.Hour
)

// MaintenanceWindow is a planned time when failures are expected: checks keep
// running, but nobody is alerted and they don't count towards uptime.
type MaintenanceWindow struct {
	ID          int64     `json:"id"`
	WorkspaceID int64     `json:"-"`
	UserID      int64     `json:"-"`
	Title       string    `json:"title"`
	StartsAt    time.Time `json:"starts_at"` // the first one, when it repeats
	EndsAt      time.Time `json:"ends_at"`
	Repeats     string    `json:"repeats"` // none, daily, or weekly
	Everything  bool      `json:"everything"`
	MonitorIDs  []int64   `json:"monitor_ids"`
	Public      bool      `json:"public"`
	CreatedAt   time.Time `json:"created_at"`
	// Active, NextStart, and NextEnd describe the window running now or the
	// next one. They are empty once a one-off window is over.
	Active    bool       `json:"active"`
	NextStart *time.Time `json:"next_start,omitempty"`
	NextEnd   *time.Time `json:"next_end,omitempty"`
}

var maintenancePeriods = map[string]time.Duration{"none": 0, "daily": 24 * time.Hour, "weekly": 7 * 24 * time.Hour}

// occurrence returns the window running at now, or the next one.
func (w MaintenanceWindow) occurrence(now time.Time) (start, end time.Time, ok bool) {
	length := w.EndsAt.Sub(w.StartsAt)
	start = w.StartsAt
	if p := maintenancePeriods[w.Repeats]; p > 0 && now.After(start) {
		start = start.Add(now.Sub(start) / p * p)
		if !now.Before(start.Add(length)) {
			start = start.Add(p)
		}
	}
	end = start.Add(length)
	return start, end, now.Before(end)
}

func (w *MaintenanceWindow) fill(now time.Time) {
	w.Active, w.NextStart, w.NextEnd = false, nil, nil
	if start, end, ok := w.occurrence(now); ok {
		w.Active, w.NextStart, w.NextEnd = !now.Before(start), &start, &end
	}
}

// maintenanceActiveSQL is occurrence in SQL: true while window w is running.
func maintenanceActiveSQL(w string) string {
	return strings.ReplaceAll(`(w.starts_at <= NOW() AND CASE w.repeats
		WHEN 'none' THEN NOW() < w.ends_at
		ELSE MOD(EXTRACT(EPOCH FROM NOW() - w.starts_at)::bigint, CASE w.repeats WHEN 'daily' THEN 86400 ELSE 604800 END)
			< EXTRACT(EPOCH FROM w.ends_at - w.starts_at) END)`, "w.", w+".")
}

// everythingInMaintenanceSQL is true while a window covers the whole workspace.
func everythingInMaintenanceSQL(workspaceExpr string) string {
	return fmt.Sprintf(`EXISTS (SELECT 1 FROM maintenance_windows mw WHERE mw.workspace_id = %s AND mw.everything AND %s)`, workspaceExpr, maintenanceActiveSQL("mw"))
}

// monitorInMaintenanceSQL is true while a window covers the monitor. extra
// narrows which windows count, such as "AND mw.public".
func monitorInMaintenanceSQL(workspaceExpr, monitorExpr, extra string) string {
	return fmt.Sprintf(`EXISTS (SELECT 1 FROM maintenance_windows mw WHERE mw.workspace_id = %s AND %s %s
		AND (mw.everything OR EXISTS (SELECT 1 FROM maintenance_window_monitors mm WHERE mm.window_id = mw.id AND mm.monitor_id = %s)))`,
		workspaceExpr, maintenanceActiveSQL("mw"), extra, monitorExpr)
}

// InMaintenance reports whether a window covers the whole workspace now.
func (s *Store) InMaintenance(ctx context.Context, workspaceID int64) (bool, error) {
	if s == nil {
		return false, nil
	}
	var on bool
	err := s.db.QueryRowContext(ctx, `SELECT `+everythingInMaintenanceSQL("$1"), workspaceID).Scan(&on)
	return on, err
}

func validateMaintenance(w *MaintenanceWindow, now time.Time) error {
	w.Title = strings.Join(strings.Fields(w.Title), " ")
	if w.Title == "" || len(w.Title) > 120 {
		return errors.New("title must be 1 to 120 characters")
	}
	if w.Repeats == "" {
		w.Repeats = "none"
	}
	period, ok := maintenancePeriods[w.Repeats]
	if !ok {
		return errors.New("repeats must be none, daily, or weekly")
	}
	w.StartsAt, w.EndsAt = w.StartsAt.UTC().Truncate(time.Second), w.EndsAt.UTC().Truncate(time.Second)
	length := w.EndsAt.Sub(w.StartsAt)
	switch {
	case w.StartsAt.IsZero() || w.EndsAt.IsZero():
		return errors.New("starts_at and ends_at are required")
	case length < time.Minute:
		return errors.New("maintenance must end at least a minute after it starts")
	case period > 0 && length >= period:
		return errors.New("a repeating window must end before the next one starts")
	case length > 30*24*time.Hour:
		return errors.New("maintenance can last at most 30 days")
	case w.StartsAt.After(now.AddDate(1, 0, 0)):
		return errors.New("maintenance can start at most a year from now")
	}
	if w.Everything {
		w.MonitorIDs = nil
		return nil
	}
	slices.Sort(w.MonitorIDs)
	w.MonitorIDs = slices.Compact(w.MonitorIDs)
	if len(w.MonitorIDs) == 0 {
		return errors.New("pick the monitors it covers, or everything")
	}
	return nil
}

// SaveMaintenance creates a window (ID 0) or updates one. A new one has to
// end in the future; setting the end of a running one to now finishes it.
func (s *Store) SaveMaintenance(ctx context.Context, w MaintenanceWindow) (MaintenanceWindow, error) {
	if s == nil {
		return MaintenanceWindow{}, errors.New("store is not available")
	}
	now := time.Now()
	if err := validateMaintenance(&w, now); err != nil {
		return MaintenanceWindow{}, err
	}
	if w.ID == 0 && w.Repeats == "none" && !w.EndsAt.After(now) {
		return MaintenanceWindow{}, errors.New("maintenance must end in the future")
	}
	tx, err := s.beginWorkspaceTx(ctx, w.WorkspaceID)
	if err != nil {
		return MaintenanceWindow{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if w.ID == 0 {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM maintenance_windows WHERE workspace_id = $1`, w.WorkspaceID).Scan(&n); err != nil {
			return MaintenanceWindow{}, err
		}
		if n >= maxMaintenanceWindows {
			return MaintenanceWindow{}, ErrMaintenanceLimit
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO maintenance_windows (workspace_id, created_by, title, starts_at, ends_at, repeats, everything, public)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id, created_at`,
			w.WorkspaceID, nullableID(w.UserID), w.Title, w.StartsAt, w.EndsAt, w.Repeats, w.Everything, w.Public).Scan(&w.ID, &w.CreatedAt)
	} else {
		err = tx.QueryRowContext(ctx, `UPDATE maintenance_windows SET title = $3, starts_at = $4, ends_at = $5, repeats = $6, everything = $7, public = $8
			WHERE id = $1 AND workspace_id = $2 RETURNING created_at`,
			w.ID, w.WorkspaceID, w.Title, w.StartsAt, w.EndsAt, w.Repeats, w.Everything, w.Public).Scan(&w.CreatedAt)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return MaintenanceWindow{}, ErrMaintenanceNotFound
	}
	if err != nil {
		return MaintenanceWindow{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM maintenance_window_monitors WHERE window_id = $1`, w.ID); err != nil {
		return MaintenanceWindow{}, err
	}
	for _, id := range w.MonitorIDs {
		// Selecting it keeps another workspace's monitor out.
		res, err := tx.ExecContext(ctx, `INSERT INTO maintenance_window_monitors (window_id, monitor_id, workspace_id)
			SELECT $1, id, workspace_id FROM monitors WHERE id = $2 AND workspace_id = $3`, w.ID, id, w.WorkspaceID)
		if err != nil {
			return MaintenanceWindow{}, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return MaintenanceWindow{}, ErrMonitorNotFound
		}
	}
	if w.MonitorIDs == nil {
		w.MonitorIDs = []int64{}
	}
	w.fill(now)
	return w, tx.Commit()
}

// ListMaintenance returns the workspace's windows: running and upcoming ones
// first, soonest first, then finished ones, newest first.
func (s *Store) ListMaintenance(ctx context.Context, workspaceID int64) ([]MaintenanceWindow, error) {
	if s == nil {
		return nil, errors.New("store is not available")
	}
	tx, err := s.beginWorkspaceTx(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	out, err := queryMaintenance(ctx, tx, `mw.workspace_id = $1`, workspaceID)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(out, func(a, b MaintenanceWindow) int {
		switch {
		case a.NextStart != nil && b.NextStart != nil:
			return a.NextStart.Compare(*b.NextStart)
		case a.NextStart != nil:
			return -1
		case b.NextStart != nil:
			return 1
		}
		return b.EndsAt.Compare(a.EndsAt)
	})
	return out, nil
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func queryMaintenance(ctx context.Context, q queryer, where string, args ...any) ([]MaintenanceWindow, error) {
	rows, err := q.QueryContext(ctx, `SELECT mw.id, mw.workspace_id, mw.title, mw.starts_at, mw.ends_at, mw.repeats, mw.everything, mw.public, mw.created_at, COALESCE(mm.monitor_id, 0)
		FROM maintenance_windows mw LEFT JOIN maintenance_window_monitors mm ON mm.window_id = mw.id
		WHERE `+where+` ORDER BY mw.id, mm.monitor_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := time.Now()
	out := []MaintenanceWindow{}
	for rows.Next() {
		w := MaintenanceWindow{MonitorIDs: []int64{}}
		var monitor int64
		if err := rows.Scan(&w.ID, &w.WorkspaceID, &w.Title, &w.StartsAt, &w.EndsAt, &w.Repeats, &w.Everything, &w.Public, &w.CreatedAt, &monitor); err != nil {
			return nil, err
		}
		if n := len(out); n == 0 || out[n-1].ID != w.ID {
			w.fill(now)
			out = append(out, w)
		}
		if monitor != 0 {
			last := &out[len(out)-1]
			last.MonitorIDs = append(last.MonitorIDs, monitor)
		}
	}
	return out, rows.Err()
}

// DeleteMaintenance removes a window and returns its title.
func (s *Store) DeleteMaintenance(ctx context.Context, workspaceID, id int64) (string, error) {
	if s == nil {
		return "", errors.New("store is not available")
	}
	tx, err := s.beginWorkspaceTx(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	var title string
	err = tx.QueryRowContext(ctx, `DELETE FROM maintenance_windows WHERE id = $1 AND workspace_id = $2 RETURNING title`, id, workspaceID).Scan(&title)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrMaintenanceNotFound
	}
	if err != nil {
		return "", err
	}
	return title, tx.Commit()
}

// PruneMaintenance removes one-off windows that ended long ago.
func (s *Store) PruneMaintenance(ctx context.Context) error {
	if s == nil {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM maintenance_windows WHERE repeats = 'none' AND ends_at < $1`, time.Now().Add(-maintenanceKept).UTC())
	return err
}
