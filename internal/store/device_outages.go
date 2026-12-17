package store

import (
	"context"
	"errors"
	"slices"
	"time"
)

// OutageState is a device that is confirmed unreachable.
type OutageState struct {
	Since    time.Time
	Reported bool // people were told, about it or about the device in front
}

// PendingOutageWorkspaces lists workspaces with unreachable devices nobody has
// been told about. First it reopens devices that were behind one that is
// reachable again: if they still don't answer after recheck, they have their
// own problem.
func (s *Store) PendingOutageWorkspaces(ctx context.Context, recheck time.Duration) ([]int64, error) {
	if s == nil {
		return nil, nil
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE device_alert_states st SET notified_at = NULL, behind_device_id = NULL, hold_until = NOW() + make_interval(secs => $1)
		WHERE st.behind_device_id IS NOT NULL
			AND NOT EXISTS (SELECT 1 FROM device_alert_states r WHERE r.device_id = st.behind_device_id AND r.interface = '')`, recheck.Seconds()); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT workspace_id FROM device_alert_states WHERE interface = '' AND notified_at IS NULL AND hold_until <= NOW()
		AND NOT `+everythingInMaintenanceSQL("device_alert_states.workspace_id"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Outages returns the workspace's devices and which are confirmed
// unreachable. Ones still on hold count as reported, so they stay quiet.
func (s *Store) Outages(ctx context.Context, workspaceID int64) ([]NetworkDevice, map[int64]OutageState, error) {
	devices, err := s.ListDevices(ctx, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT device_id, firing_since, notified_at IS NOT NULL OR hold_until > NOW() FROM device_alert_states WHERE workspace_id = $1 AND interface = ''`, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	states := map[int64]OutageState{}
	for rows.Next() {
		var id int64
		var st OutageState
		if err := rows.Scan(&id, &st.Since, &st.Reported); err != nil {
			return nil, nil, err
		}
		states[id] = st
	}
	return devices, states, rows.Err()
}

// ClaimOutage marks unreachable devices as told about and returns the ones
// this call claimed, so only one server sends the alert. behind is the failed
// device they are reached through; it is kept only while that device has an
// alert of its own, since its recovery is what reopens them.
func (s *Store) ClaimOutage(ctx context.Context, workspaceID int64, deviceIDs []int64, behind int64) (map[int64]bool, error) {
	if s == nil {
		return nil, errors.New("store is not available")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Lock the devices before their alert rows, in the order a poll does, so
	// the two can't wait on each other.
	lock := append([]int64{behind}, deviceIDs...)
	slices.Sort(lock)
	for _, id := range lock {
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM network_devices WHERE id = $1 FOR KEY SHARE`, id); err != nil {
			return nil, err
		}
	}
	claimed := map[int64]bool{}
	for _, id := range deviceIDs {
		res, err := tx.ExecContext(ctx, `
			UPDATE device_alert_states st SET notified_at = NOW(),
				behind_device_id = front.id,
				emailed_to = CASE WHEN front.id IS NOT NULL AND d.notify_email <> COALESCE(front.notify_email, '') THEN d.notify_email ELSE '' END
			FROM network_devices d
			LEFT JOIN network_devices front ON front.id = $3 AND front.id <> d.id
				AND EXISTS (SELECT 1 FROM device_alert_states r WHERE r.device_id = front.id AND r.interface = '')
			WHERE st.device_id = $1 AND d.id = st.device_id AND st.workspace_id = $2 AND st.interface = '' AND st.notified_at IS NULL`, id, workspaceID, behind)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			claimed[id] = true
		}
	}
	return claimed, tx.Commit()
}
