package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
)

var ErrAlertNotOpen = errors.New("that alert is no longer open")

// OpenAlert is something that is wrong now, whichever feature noticed it.
type OpenAlert struct {
	// Key names the subject and stays the same each time it has a problem:
	// monitor:12, rule:3, host:4:9 (rule, agent), device:5, interface:5:Gi1,
	// or agent:9.
	Key   string `json:"key"`
	Group string `json:"group"` // the channel event it belongs to
	Title string `json:"title"`
	// Detail is the last error or reading.
	Detail string    `json:"detail,omitempty"`
	Since  time.Time `json:"since"`
	Href   string    `json:"href"`
	// AckedBy is who said they are looking into it.
	AckedBy      string     `json:"acked_by,omitempty"`
	AckedAt      *time.Time `json:"acked_at,omitempty"`
	SnoozedBy    string     `json:"snoozed_by,omitempty"`
	SnoozedUntil *time.Time `json:"snoozed_until,omitempty"`
	// Resolved is set on a snoozed subject that has no problem right now.
	Resolved bool `json:"resolved,omitempty"`
	// Email is the address the subject's alerts go to besides channels.
	Email string `json:"-"`
}

// OpenAlerts lists what is wrong in a workspace now, newest first, with who is
// on it. Planned maintenance is left out, and so are devices that are only
// unreachable because the one in front of them is.
func (s *Store) OpenAlerts(ctx context.Context, workspaceID int64) ([]OpenAlert, error) {
	if off, err := s.InMaintenance(ctx, workspaceID); err != nil || off {
		return []OpenAlert{}, err
	}
	return s.AllOpenAlerts(ctx, workspaceID, false)
}

// AllOpenAlerts is OpenAlerts that, with all set, also includes what planned
// maintenance or a failed device in front would hide.
func (s *Store) AllOpenAlerts(ctx context.Context, workspaceID int64, all bool) ([]OpenAlert, error) {
	if s == nil {
		return nil, errors.New("store is not available")
	}
	out := []OpenAlert{}
	tx, err := s.beginWorkspaceTx(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `
		SELECT 'monitor:' || m.id, 'monitors', m.name || CASE WHEN m.protocol = 'heartbeat' THEN ' didn''t complete' ELSE ' is down' END, m.last_error, COALESCE(m.last_status_change_at, m.created_at), '/monitors', m.notify_email
		FROM monitors m
		WHERE m.workspace_id = $1 AND m.enabled AND m.status = 'down' AND ($2 OR NOT `+monitorInMaintenanceSQL("m.workspace_id", "m.id", "")+`)
		UNION ALL
		SELECT 'rule:' || r.id, 'alert_rules', COALESCE(NULLIF(r.name, ''), r.target), r.protocol || ' to ' || r.target || COALESCE(':' || r.port, ''),
			COALESCE(r.firing_since, r.last_triggered_at, r.created_at), '/alerts', r.recipient_email
		FROM alert_rules r WHERE r.workspace_id = $1 AND r.enabled AND r.last_state = 'alert'
		UNION ALL
		SELECT 'host:' || st.rule_id || ':' || st.agent_id, 'hosts',
			a.name || ': ' || CASE r.metric WHEN 'cpu' THEN 'CPU' ELSE INITCAP(r.metric) END || ' high',
			ROUND(st.value::numeric) || '% now, alerts from ' || ROUND(r.threshold::numeric) || '%', st.firing_since, '/hosts', r.notify_email
		FROM host_alert_states st JOIN host_alert_rules r ON r.id = st.rule_id JOIN probe_agents a ON a.id = st.agent_id
		WHERE st.workspace_id = $1 AND r.enabled
		UNION ALL
		SELECT CASE WHEN st.interface = '' THEN 'device:' || d.id ELSE 'interface:' || d.id || ':' || st.interface END, 'devices',
			d.name || CASE WHEN st.interface = '' THEN ' is unreachable' ELSE ': ' || st.interface || ' is down' END,
			CASE WHEN st.interface <> '' THEN d.address ELSE d.last_error END
				|| COALESCE((SELECT ' ' || COUNT(*) || ' more behind it.' FROM device_alert_states b WHERE b.behind_device_id = d.id HAVING COUNT(*) > 0), ''),
			st.firing_since, '/devices', d.notify_email
		FROM device_alert_states st JOIN network_devices d ON d.id = st.device_id
		WHERE st.workspace_id = $1 AND ($2 OR st.behind_device_id IS NULL)
		UNION ALL
		SELECT 'agent:' || a.id, 'agents', a.name || ' is offline', a.hostname, a.offline_since, '/agents', ''
		FROM probe_agents a WHERE a.workspace_id = $1 AND a.offline_since IS NOT NULL`, workspaceID, all)
	if err != nil {
		return nil, fmt.Errorf("list open alerts: %w", err)
	}
	index := map[string]int{}
	for rows.Next() {
		var a OpenAlert
		if err := rows.Scan(&a.Key, &a.Group, &a.Title, &a.Detail, &a.Since, &a.Href, &a.Email); err != nil {
			rows.Close()
			return nil, err
		}
		index[a.Key] = len(out)
		out = append(out, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Names come from users, which the workspace role can't read; the query
	// asks for this workspace's rows only.
	handled, err := s.db.QueryContext(ctx, `SELECT h.alert_key, h.title, COALESCE(NULLIF(a.name, ''), a.email, ''), h.acked_at, h.acked_since,
			COALESCE(NULLIF(z.name, ''), z.email, ''), h.snoozed_until
		FROM alert_handling h LEFT JOIN users a ON a.id = h.acked_by LEFT JOIN users z ON z.id = h.snoozed_by
		WHERE h.workspace_id = $1`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer handled.Close()
	now := time.Now()
	for handled.Next() {
		var key, title, acker, snoozer string
		var acked, since, until sql.NullTime
		if err := handled.Scan(&key, &title, &acker, &acked, &since, &snoozer, &until); err != nil {
			return nil, err
		}
		snoozed := until.Valid && until.Time.After(now)
		i, open := index[key]
		if !open {
			if !snoozed {
				continue
			}
			i = len(out)
			out = append(out, OpenAlert{Key: key, Title: title, Resolved: true, Since: until.Time})
		}
		if acked.Valid && since.Valid && since.Time.Equal(out[i].Since) {
			t := acked.Time
			out[i].AckedAt, out[i].AckedBy = &t, acker
		}
		if snoozed {
			t := until.Time
			out[i].SnoozedUntil, out[i].SnoozedBy = &t, snoozer
		}
	}
	if err := handled.Err(); err != nil {
		return nil, err
	}
	slices.SortStableFunc(out, func(a, b OpenAlert) int { return b.Since.Compare(a.Since) })
	return out, nil
}

// AckAlert says userID is looking into an open alert, or with on false, that
// nobody is.
func (s *Store) AckAlert(ctx context.Context, workspaceID, userID int64, alert OpenAlert, on bool) error {
	return s.handleAlert(ctx, workspaceID, `INSERT INTO alert_handling (workspace_id, alert_key, title, acked_by, acked_at, acked_since)
		VALUES ($1, $2, $3, CASE WHEN $6 THEN $4::bigint END, CASE WHEN $6 THEN NOW() END, CASE WHEN $6 THEN $5::timestamptz END)
		ON CONFLICT (workspace_id, alert_key) DO UPDATE SET title = EXCLUDED.title, acked_by = EXCLUDED.acked_by, acked_at = EXCLUDED.acked_at, acked_since = EXCLUDED.acked_since`,
		workspaceID, alert.Key, clip(alert.Title, 200), userID, alert.Since, on)
}

// SnoozeAlert silences a subject's alerts until a time. A zero time wakes it.
func (s *Store) SnoozeAlert(ctx context.Context, workspaceID, userID int64, alert OpenAlert, until time.Time) error {
	var at any
	if !until.IsZero() {
		at = until.UTC()
	}
	return s.handleAlert(ctx, workspaceID, `INSERT INTO alert_handling (workspace_id, alert_key, title, snoozed_by, snoozed_until)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (workspace_id, alert_key) DO UPDATE SET title = EXCLUDED.title, snoozed_by = EXCLUDED.snoozed_by, snoozed_until = EXCLUDED.snoozed_until`,
		workspaceID, alert.Key, clip(alert.Title, 200), userID, at)
}

func (s *Store) handleAlert(ctx context.Context, workspaceID int64, query string, args ...any) error {
	if s == nil {
		return errors.New("store is not available")
	}
	tx, err := s.beginWorkspaceTx(ctx, workspaceID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return err
	}
	return tx.Commit()
}

// AlertSnoozed reports whether a subject's alerts are silenced now.
func (s *Store) AlertSnoozed(ctx context.Context, workspaceID int64, key string) (bool, error) {
	if s == nil {
		return false, nil
	}
	var on bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM alert_handling WHERE workspace_id = $1 AND alert_key = $2 AND snoozed_until > NOW())`, workspaceID, key).Scan(&on)
	return on, err
}

// RuleAcked reports whether someone is on an alert rule that is firing.
func (s *Store) RuleAcked(ctx context.Context, workspaceID, ruleID int64) (bool, error) {
	if s == nil {
		return false, nil
	}
	var on bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM alert_handling h JOIN alert_rules r ON r.id = $2 AND r.workspace_id = h.workspace_id
		WHERE h.workspace_id = $1 AND h.alert_key = 'rule:' || r.id AND h.acked_since = r.firing_since)`, workspaceID, ruleID).Scan(&on)
	return on, err
}

// EndedSnooze is a snooze that just ran out.
type EndedSnooze struct {
	WorkspaceID int64
	Key, Title  string
}

// ClaimEndedSnoozes returns snoozes that ran out, each to one caller only.
func (s *Store) ClaimEndedSnoozes(ctx context.Context) ([]EndedSnooze, error) {
	if s == nil {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `UPDATE alert_handling SET snoozed_until = NULL WHERE snoozed_until <= NOW() RETURNING workspace_id, alert_key, title`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EndedSnooze
	for rows.Next() {
		var e EndedSnooze
		if err := rows.Scan(&e.WorkspaceID, &e.Key, &e.Title); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
