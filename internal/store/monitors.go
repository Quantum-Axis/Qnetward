package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"qnetward/internal/engine/httpcheck"
)

var (
	ErrMonitorNotFound  = errors.New("monitor not found")
	ErrMonitorLimit     = errors.New("this workspace has reached its plan's monitor limit")
	ErrMonitorDuplicate = errors.New("this target is already monitored")
	ErrMonitorAgent     = errors.New("that agent isn't in this workspace")
	// ErrPingArrived means a heartbeat was pinged just as it was about to be
	// recorded as missed.
	ErrPingArrived = errors.New("the ping arrived after all")
)

// MonitorIntervals are the check intervals a monitor can use, in seconds.
var MonitorIntervals = []int{30, 60, 300, 600, 1800, 3600}

// How often a heartbeat can be expected, and how late it may be.
const (
	MinHeartbeatPeriod = time.Minute
	MaxHeartbeatPeriod = 31 * 24 * time.Hour
	MaxHeartbeatGrace  = 7 * 24 * time.Hour
)

// HTTPOptionsAgentVersion is the first agent that can send custom requests and
// check responses.
const HTTPOptionsAgentVersion = "0.7.0"

// monitorRecentChecks is how many checks the list returns per monitor.
const monitorRecentChecks = 30

// MonitorTLSWarnWithin is how close to expiry a certificate gets a warning.
const MonitorTLSWarnWithin = 14 * 24 * time.Hour

type Monitor struct {
	ID                 int64      `json:"id"`
	WorkspaceID        int64      `json:"-"`
	UserID             int64      `json:"-"`
	Name               string     `json:"name"`
	Protocol           string     `json:"protocol"`
	Target             string     `json:"target"`
	Port               *int       `json:"port,omitempty"`
	IntervalSeconds    int        `json:"interval_seconds"`
	NotifyEmail        string     `json:"notify_email"`
	Enabled            bool       `json:"enabled"`
	Status             string     `json:"status"`
	LastCheckedAt      *time.Time `json:"last_checked_at,omitempty"`
	LastStatusChangeAt *time.Time `json:"last_status_change_at,omitempty"`
	LastRttMs          *float64   `json:"last_rtt_ms,omitempty"`
	LastError          string     `json:"last_error,omitempty"`
	ExpectedStatus     *int       `json:"expected_status,omitempty"`
	LastStatusCode     *int       `json:"last_status_code,omitempty"`
	TLSExpiresAt       *time.Time `json:"tls_expires_at,omitempty"`
	// HTTP is what an http monitor sends and expects beyond a plain GET, with
	// header values left out. HTTPHeaders holds those, sealed.
	HTTP        *httpcheck.Options `json:"http,omitempty"`
	HTTPHeaders string             `json:"-"`
	// GraceSeconds is how late a heartbeat may be before it counts as missed.
	GraceSeconds   int    `json:"grace_seconds,omitempty"`
	HeartbeatToken string `json:"-"`
	// HeartbeatURL is what the job calls; the API fills it in.
	HeartbeatURL string     `json:"heartbeat_url,omitempty"`
	LastPingAt   *time.Time `json:"last_ping_at,omitempty"`
	// PingStartedAt is set while the job has said it started but not finished.
	PingStartedAt *time.Time `json:"ping_started_at,omitempty"`
	// Cloud says the server is one of the places the monitor runs from.
	Cloud bool `json:"-"`
	// CloudDown says the server's own last check of it failed.
	CloudDown bool `json:"-"`
	// Maintenance is set on lists while a planned window covers it.
	Maintenance bool `json:"maintenance,omitempty"`
	// Locations are the places the monitor runs from, each with its latest result.
	Locations []MonitorLocation `json:"locations"`
	// LocationIDs sets those places on save: 0 is Qnetward's servers, anything
	// else a probe agent's id. Nil keeps them as they are, or means the servers
	// alone for a new monitor.
	LocationIDs  []int64        `json:"-"`
	NextRunAt    time.Time      `json:"next_run_at"`
	CreatedAt    time.Time      `json:"created_at"`
	Uptime24h    *float64       `json:"uptime_24h,omitempty"`
	RecentChecks []MonitorCheck `json:"recent_checks"`
	// OverPlan is set on lists when the workspace's plan doesn't cover this
	// one, so it waits (see plan_caps.go).
	OverPlan bool `json:"over_plan,omitempty"`
}

type MonitorCheck struct {
	CheckedAt   time.Time `json:"checked_at"`
	OK          bool      `json:"ok"`
	RttMs       *float64  `json:"rtt_ms,omitempty"`
	LossPercent float64   `json:"loss_percent"`
	StatusCode  *int      `json:"status_code,omitempty"`
	Error       string    `json:"error,omitempty"`
	// TLSExpiresAt is the certificate expiry seen by an HTTPS check.
	TLSExpiresAt *time.Time `json:"-"`
	// AgentID is the probe agent that ran the check; nil means the server.
	AgentID *int64 `json:"agent_id,omitempty"`
	// Attempts is how many tries the check took; more than 1 means it failed
	// at first.
	Attempts int `json:"attempts"`
	// Maintenance is set when it ran during planned maintenance.
	Maintenance bool `json:"maintenance,omitempty"`
	// Timing is where an HTTP check's time went.
	Timing *httpcheck.Timing `json:"timing,omitempty"`
	// Ping marks a call from a heartbeat's job, and Missed the lack of one.
	Ping   bool `json:"-"`
	Missed bool `json:"-"`
}

// MonitorLocation is one place a monitor runs from and what it last saw.
type MonitorLocation struct {
	// AgentID is 0 for Qnetward's servers.
	AgentID       int64      `json:"agent_id"`
	Name          string     `json:"name,omitempty"`
	Status        string     `json:"status"`
	LastCheckedAt *time.Time `json:"last_checked_at,omitempty"`
	LastRttMs     *float64   `json:"last_rtt_ms,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
	// Online is false for an agent that stopped checking in; its last result
	// no longer counts towards the monitor's status.
	Online bool `json:"online"`
}

// MaxMonitorLocations is the most places any plan lets one monitor run from.
const MaxMonitorLocations = 20

// MonitorOutcome is what recording a check changed.
type MonitorOutcome struct {
	// Previous is the status before the check: pending, up, or down.
	Previous string
	// Status is the monitor's status after it, across all its locations.
	Status string
	// TellDown and TellUp say whether to alert. They follow what people were
	// told rather than the status, so an outage that outlasts planned
	// maintenance is reported when the maintenance ends.
	TellDown, TellUp bool
	// WarnTLS is set the first time a certificate is seen within
	// MonitorTLSWarnWithin of expiring.
	WarnTLS bool
}

const monitorColumns = `id, workspace_id, COALESCE(user_id, 0), name, protocol, target, port,
	interval_seconds, notify_email, enabled, status, last_checked_at,
	last_status_change_at, last_rtt_ms, last_error, next_run_at, created_at,
	expected_status, last_status_code, tls_expires_at, cloud,
	http_options, http_headers, grace_seconds, COALESCE(heartbeat_token, ''), last_ping_at, ping_started_at`

// SaveMonitor creates a monitor, or updates one in the same workspace. A new
// or re-pointed monitor is checked right away. limit caps how many monitors
// the workspace may have; 0 means no cap.
func (s *Store) SaveMonitor(ctx context.Context, m Monitor, limit int) (Monitor, error) {
	if s == nil {
		return Monitor{}, errors.New("store is not available")
	}
	if err := validateMonitor(&m); err != nil {
		return Monitor{}, err
	}

	tx, err := s.beginWorkspaceTx(ctx, m.WorkspaceID)
	if err != nil {
		return Monitor{}, err
	}
	defer func() { _ = tx.Rollback() }()

	locations, err := cleanLocationIDs(m.LocationIDs)
	if err != nil {
		return Monitor{}, err
	}
	if m.ID == 0 && locations == nil {
		locations = []int64{0}
	}
	// The foreign key alone would accept another workspace's agent.
	for _, id := range locations {
		if id == 0 {
			continue
		}
		var name, version string
		err := tx.QueryRowContext(ctx, `SELECT name, version FROM probe_agents WHERE id = $1 AND workspace_id = $2`, id, m.WorkspaceID).Scan(&name, &version)
		if errors.Is(err, sql.ErrNoRows) {
			return Monitor{}, ErrMonitorAgent
		}
		if err != nil {
			return Monitor{}, err
		}
		if m.HTTP != nil && version != "" && !VersionAtLeast(version, HTTPOptionsAgentVersion) {
			return Monitor{}, fmt.Errorf("%s runs agent %s; update it to %s to send custom requests or check responses from there", name, version, HTTPOptionsAgentVersion)
		}
	}
	var options any
	if m.HTTP != nil {
		raw, err := json.Marshal(m.HTTP.WithoutValues())
		if err != nil {
			return Monitor{}, err
		}
		options = string(raw)
	}
	var token any
	if m.Protocol == "heartbeat" {
		if m.HeartbeatToken == "" {
			return Monitor{}, errors.New("a heartbeat needs a token")
		}
		token = m.HeartbeatToken
	}

	var saved Monitor
	if m.ID == 0 {
		if limit > 0 {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM monitors WHERE workspace_id = $1`, m.WorkspaceID).Scan(&count); err != nil {
				return Monitor{}, err
			}
			if count >= limit {
				return Monitor{}, ErrMonitorLimit
			}
		}
		err = scanMonitor(tx.QueryRowContext(ctx, `
			INSERT INTO monitors (workspace_id, user_id, name, protocol, target, port, interval_seconds, notify_email, enabled, expected_status, http_options, http_headers, grace_seconds, heartbeat_token)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
			RETURNING `+monitorColumns,
			m.WorkspaceID, nullableID(m.UserID), m.Name, m.Protocol, m.Target, m.Port, m.IntervalSeconds, m.NotifyEmail, m.Enabled, m.ExpectedStatus, options, m.HTTPHeaders, m.GraceSeconds, token,
		), &saved)
	} else {
		// Pointing a monitor somewhere else discards the old target's status.
		err = scanMonitor(tx.QueryRowContext(ctx, `
			UPDATE monitors SET
				status = CASE WHEN protocol = $3 AND target = $4 AND port IS NOT DISTINCT FROM $5 THEN status ELSE 'pending' END,
				last_checked_at = CASE WHEN protocol = $3 AND target = $4 AND port IS NOT DISTINCT FROM $5 THEN last_checked_at END,
				last_status_change_at = CASE WHEN protocol = $3 AND target = $4 AND port IS NOT DISTINCT FROM $5 THEN last_status_change_at END,
				last_rtt_ms = CASE WHEN protocol = $3 AND target = $4 AND port IS NOT DISTINCT FROM $5 THEN last_rtt_ms END,
				last_error = CASE WHEN protocol = $3 AND target = $4 AND port IS NOT DISTINCT FROM $5 THEN last_error ELSE '' END,
				told_down = told_down AND protocol = $3 AND target = $4 AND port IS NOT DISTINCT FROM $5,
				last_status_code = CASE WHEN protocol = $3 AND target = $4 AND port IS NOT DISTINCT FROM $5 THEN last_status_code END,
				tls_expires_at = CASE WHEN protocol = $3 AND target = $4 AND port IS NOT DISTINCT FROM $5 THEN tls_expires_at END,
				next_run_at = CASE
					-- A resumed heartbeat gets a full period before it's missed.
					WHEN $3 = 'heartbeat' AND protocol = $3 AND $9 AND NOT enabled THEN NOW() + make_interval(secs => $7::int + $13::int)
					WHEN $3 = 'heartbeat' AND protocol = $3 AND (interval_seconds <> $7 OR grace_seconds <> $13)
						THEN COALESCE(last_ping_at, NOW()) + make_interval(secs => $7::int + $13::int)
					WHEN protocol = $3 AND target = $4 AND port IS NOT DISTINCT FROM $5 AND (enabled OR NOT $9)
						AND http_options IS NOT DISTINCT FROM $11::jsonb AND http_headers = $12 THEN next_run_at
					ELSE NOW()
				END,
				last_ping_at = CASE WHEN protocol = $3 THEN last_ping_at END,
				ping_started_at = CASE WHEN protocol = $3 THEN ping_started_at END,
				-- The address a job already calls stays the same.
				heartbeat_token = CASE WHEN $14::text IS NULL THEN NULL ELSE COALESCE(heartbeat_token, $14) END,
				http_options = $11::jsonb,
				http_headers = $12,
				grace_seconds = $13,
				name = $6,
				protocol = $3,
				target = $4,
				port = $5,
				interval_seconds = $7,
				notify_email = $8,
				enabled = $9,
				expected_status = $10
			WHERE id = $1 AND workspace_id = $2
			RETURNING `+monitorColumns,
			m.ID, m.WorkspaceID, m.Protocol, m.Target, m.Port, m.Name, m.IntervalSeconds, m.NotifyEmail, m.Enabled, m.ExpectedStatus, options, m.HTTPHeaders, m.GraceSeconds, token,
		), &saved)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Monitor{}, ErrMonitorNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return Monitor{}, ErrMonitorDuplicate
	}
	if err != nil {
		return Monitor{}, err
	}
	saved.RecentChecks = []MonitorCheck{}

	if locations != nil {
		cloud := slices.Contains(locations, 0)
		for _, id := range locations {
			var agent any
			if id != 0 {
				agent = id
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO monitor_locations (monitor_id, workspace_id, agent_id) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, saved.ID, saved.WorkspaceID, agent); err != nil {
				return Monitor{}, err
			}
		}
		existing, err := tx.QueryContext(ctx, `SELECT id, COALESCE(agent_id, 0) FROM monitor_locations WHERE monitor_id = $1`, saved.ID)
		if err != nil {
			return Monitor{}, err
		}
		var drop []int64
		for existing.Next() {
			var rowID, agentID int64
			if err := existing.Scan(&rowID, &agentID); err != nil {
				existing.Close()
				return Monitor{}, err
			}
			if !slices.Contains(locations, agentID) {
				drop = append(drop, rowID)
			}
		}
		if err := existing.Err(); err != nil {
			return Monitor{}, err
		}
		existing.Close()
		for _, rowID := range drop {
			if _, err := tx.ExecContext(ctx, `DELETE FROM monitor_locations WHERE id = $1`, rowID); err != nil {
				return Monitor{}, err
			}
		}
		// A monitor the server starts running is checked right away.
		if err := tx.QueryRowContext(ctx, `
			UPDATE monitors SET cloud = $2, next_run_at = CASE WHEN cloud = $2 THEN next_run_at ELSE NOW() END
			WHERE id = $1 RETURNING cloud, next_run_at`, saved.ID, cloud).Scan(&saved.Cloud, &saved.NextRunAt); err != nil {
			return Monitor{}, err
		}
	}
	// A new or re-pointed monitor starts over in every location.
	if saved.Status == "pending" && saved.LastCheckedAt == nil {
		if _, err := tx.ExecContext(ctx, `UPDATE monitor_locations SET status = 'pending', last_checked_at = NULL, last_rtt_ms = NULL, last_error = '' WHERE monitor_id = $1`, saved.ID); err != nil {
			return Monitor{}, err
		}
	}
	byMonitor, err := loadMonitorLocations(ctx, tx, saved.WorkspaceID, saved.ID)
	if err != nil {
		return Monitor{}, err
	}
	saved.Locations = byMonitor[saved.ID]
	return saved, tx.Commit()
}

// cleanLocationIDs drops repeats and rejects ids that can't be a location.
func cleanLocationIDs(ids []int64) ([]int64, error) {
	if ids == nil {
		return nil, nil
	}
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id < 0 {
			return nil, errors.New("locations must be 0 for Qnetward's servers or a probe agent's id")
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("pick at least one place to run the monitor from")
	}
	if len(out) > MaxMonitorLocations {
		return nil, fmt.Errorf("a monitor can run from at most %d places", MaxMonitorLocations)
	}
	return out, nil
}

// loadMonitorLocations returns each monitor's locations, servers first.
// monitorID 0 loads them for the whole workspace.
func loadMonitorLocations(ctx context.Context, tx *sql.Tx, workspaceID, monitorID int64) (map[int64][]MonitorLocation, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT l.monitor_id, COALESCE(l.agent_id, 0), COALESCE(a.name, ''), l.status, l.last_checked_at, l.last_rtt_ms, l.last_error,
			l.agent_id IS NULL OR COALESCE(a.last_seen_at > NOW() - make_interval(secs => $3), FALSE)
		FROM monitor_locations l LEFT JOIN probe_agents a ON a.id = l.agent_id
		WHERE l.workspace_id = $1 AND ($2 = 0 OR l.monitor_id = $2)
		ORDER BY l.monitor_id, l.agent_id NULLS FIRST`, workspaceID, monitorID, AgentOnlineWithin.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]MonitorLocation{}
	for rows.Next() {
		var id int64
		var l MonitorLocation
		var checked sql.NullTime
		var rtt sql.NullFloat64
		if err := rows.Scan(&id, &l.AgentID, &l.Name, &l.Status, &checked, &rtt, &l.LastError, &l.Online); err != nil {
			return nil, err
		}
		if checked.Valid {
			t := checked.Time
			l.LastCheckedAt = &t
		}
		if rtt.Valid {
			v := rtt.Float64
			l.LastRttMs = &v
		}
		out[id] = append(out[id], l)
	}
	return out, rows.Err()
}

// ListMonitors returns the workspace's monitors with their uptime over the
// last 24 hours and their most recent checks, oldest first.
func (s *Store) ListMonitors(ctx context.Context, workspaceID int64) ([]Monitor, error) {
	if s == nil {
		return nil, errors.New("store is not available")
	}
	tx, err := s.beginWorkspaceTx(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `SELECT `+monitorColumns+` FROM monitors WHERE workspace_id = $1 ORDER BY created_at, id`, workspaceID)
	if err != nil {
		return nil, err
	}
	monitors := make([]Monitor, 0, 8)
	index := map[int64]int{}
	for rows.Next() {
		var m Monitor
		if err := scanMonitor(rows, &m); err != nil {
			rows.Close()
			return nil, err
		}
		m.RecentChecks = []MonitorCheck{}
		m.Locations = []MonitorLocation{}
		index[m.ID] = len(monitors)
		monitors = append(monitors, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if len(monitors) == 0 {
		return monitors, nil
	}

	locations, err := loadMonitorLocations(ctx, tx, workspaceID, 0)
	if err != nil {
		return nil, err
	}
	for id, list := range locations {
		if i, ok := index[id]; ok {
			monitors[i].Locations = list
		}
	}

	quiet, err := tx.QueryContext(ctx, `SELECT m.id FROM monitors m WHERE m.workspace_id = $1 AND `+monitorInMaintenanceSQL("m.workspace_id", "m.id", ""), workspaceID)
	if err != nil {
		return nil, err
	}
	for quiet.Next() {
		var id int64
		if err := quiet.Scan(&id); err != nil {
			quiet.Close()
			return nil, err
		}
		if i, ok := index[id]; ok {
			monitors[i].Maintenance = true
		}
	}
	if err := quiet.Err(); err != nil {
		return nil, err
	}
	quiet.Close()

	uptime, err := tx.QueryContext(ctx, `
		SELECT monitor_id, COUNT(*) FILTER (WHERE ok)::float8 / COUNT(*) * 100
		FROM monitor_checks
		WHERE workspace_id = $1 AND checked_at > NOW() - INTERVAL '24 hours' AND NOT maintenance
		GROUP BY monitor_id
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	for uptime.Next() {
		var id int64
		var pct float64
		if err := uptime.Scan(&id, &pct); err != nil {
			uptime.Close()
			return nil, err
		}
		if i, ok := index[id]; ok {
			monitors[i].Uptime24h = &pct
		}
	}
	if err := uptime.Err(); err != nil {
		return nil, err
	}
	uptime.Close()

	checks, err := tx.QueryContext(ctx, `
		SELECT monitor_id, checked_at, ok, rtt_ms, loss_percent, status_code, error, agent_id, attempts, maintenance, dns_ms, connect_ms, tls_ms, wait_ms, download_ms
		FROM (
			SELECT *, ROW_NUMBER() OVER (PARTITION BY monitor_id ORDER BY checked_at DESC) AS n
			FROM monitor_checks
			WHERE workspace_id = $1
		) recent
		WHERE n <= $2
		ORDER BY monitor_id, checked_at
	`, workspaceID, monitorRecentChecks)
	if err != nil {
		return nil, err
	}
	defer checks.Close()
	for checks.Next() {
		var id int64
		var c MonitorCheck
		var rtt sql.NullFloat64
		var code, agent sql.NullInt64
		var t [5]sql.NullFloat64
		if err := checks.Scan(&id, &c.CheckedAt, &c.OK, &rtt, &c.LossPercent, &code, &c.Error, &agent, &c.Attempts, &c.Maintenance, &t[0], &t[1], &t[2], &t[3], &t[4]); err != nil {
			return nil, err
		}
		if t[3].Valid {
			c.Timing = &httpcheck.Timing{DNS: t[0].Float64, Connect: t[1].Float64, TLS: t[2].Float64, Wait: t[3].Float64, Download: t[4].Float64}
		}
		c.StatusCode = nullIntPtr(code)
		if agent.Valid {
			v := agent.Int64
			c.AgentID = &v
		}
		if rtt.Valid {
			v := rtt.Float64
			c.RttMs = &v
		}
		if i, ok := index[id]; ok {
			monitors[i].RecentChecks = append(monitors[i].RecentChecks, c)
		}
	}
	return monitors, checks.Err()
}

func (s *Store) DeleteMonitor(ctx context.Context, workspaceID, monitorID int64) error {
	if s == nil {
		return errors.New("store is not available")
	}
	tx, err := s.beginWorkspaceTx(ctx, workspaceID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `DELETE FROM monitors WHERE id = $1 AND workspace_id = $2`, monitorID, workspaceID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrMonitorNotFound
	}
	return tx.Commit()
}

// ClaimDueMonitors picks up to limit enabled monitors whose check is due and
// moves their next run one interval ahead, so another instance won't take
// them. Monitors that run only from agents are left to them. It works across
// workspaces and runs as the login role.
func (s *Store) ClaimDueMonitors(ctx context.Context, limit int) ([]Monitor, error) {
	if s == nil {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		UPDATE monitors m
		SET next_run_at = NOW() + make_interval(secs => m.interval_seconds)
		WHERE m.id IN (
			SELECT id FROM monitors
			WHERE enabled AND cloud AND next_run_at <= NOW()
				-- A heartbeat isn't late until its job has called once.
				AND (protocol <> 'heartbeat' OR last_ping_at IS NOT NULL)
				AND `+withinPlanSQL("id", "monitors", "t.enabled", monitorCap)+`
			ORDER BY next_run_at
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		RETURNING `+monitorColumns+`,
			EXISTS (SELECT 1 FROM monitor_locations l WHERE l.monitor_id = m.id AND l.agent_id IS NULL AND l.status = 'down')`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var due []Monitor
	for rows.Next() {
		var m Monitor
		if err := scanMonitor(scanWithExtra{rows, []any{&m.CloudDown}}, &m); err != nil {
			return nil, err
		}
		due = append(due, m)
	}
	return due, rows.Err()
}

// RecordMonitorCheck stores one check from one of the monitor's locations
// (check.AgentID, nil for the server) and works out the monitor's status from
// all of them: up when any location that is still reporting sees it up, down
// only when every one of them sees it down. A lone failing location never
// takes the monitor down, and an offline agent's stale result doesn't count.
func (s *Store) RecordMonitorCheck(ctx context.Context, m Monitor, check MonitorCheck) (MonitorOutcome, error) {
	if s == nil {
		return MonitorOutcome{}, errors.New("store is not available")
	}
	tx, err := s.beginWorkspaceTx(ctx, m.WorkspaceID)
	if err != nil {
		return MonitorOutcome{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var out MonitorOutcome
	var warned, lastPing sql.NullTime
	var told, quiet bool
	err = tx.QueryRowContext(ctx, `SELECT m.status, m.tls_warned_expiry, m.told_down, m.last_ping_at, `+monitorInMaintenanceSQL("m.workspace_id", "m.id", "")+`
		FROM monitors m WHERE m.id = $1 FOR UPDATE OF m`, m.ID).Scan(&out.Previous, &warned, &told, &lastPing, &quiet)
	if errors.Is(err, sql.ErrNoRows) {
		return MonitorOutcome{}, ErrMonitorNotFound
	}
	if err != nil {
		return MonitorOutcome{}, err
	}
	if check.Missed && lastPing.Valid && (m.LastPingAt == nil || lastPing.Time.After(*m.LastPingAt)) {
		return MonitorOutcome{}, ErrPingArrived
	}

	seen := "down"
	if check.OK {
		seen = "up"
	}
	placed, err := tx.ExecContext(ctx, `
		UPDATE monitor_locations SET status = $3, last_checked_at = $4, last_rtt_ms = $5, last_error = $6
		WHERE monitor_id = $1 AND agent_id IS NOT DISTINCT FROM $2
	`, m.ID, check.AgentID, seen, check.CheckedAt.UTC(), check.RttMs, check.Error)
	if err != nil {
		return MonitorOutcome{}, err
	}
	// The monitor no longer runs from there; drop the late result.
	if n, _ := placed.RowsAffected(); n == 0 {
		return MonitorOutcome{}, ErrMonitorNotFound
	}

	var timing [5]any
	if t := check.Timing; t != nil {
		timing = [5]any{t.DNS, t.Connect, t.TLS, t.Wait, t.Download}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO monitor_checks (monitor_id, workspace_id, checked_at, ok, rtt_ms, loss_percent, status_code, error, agent_id, attempts, maintenance,
			dns_ms, connect_ms, tls_ms, wait_ms, download_ms)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
	`, m.ID, m.WorkspaceID, check.CheckedAt.UTC(), check.OK, check.RttMs, check.LossPercent, check.StatusCode, check.Error, check.AgentID, min(max(check.Attempts, 1), 10), quiet,
		timing[0], timing[1], timing[2], timing[3], timing[4]); err != nil {
		return MonitorOutcome{}, err
	}

	var warnedExpiry any
	if warned.Valid {
		warnedExpiry = warned.Time
	}
	if exp := check.TLSExpiresAt; exp != nil && time.Until(*exp) < MonitorTLSWarnWithin && (!warned.Valid || !warned.Time.Equal(*exp)) {
		out.WarnTLS = true
		warnedExpiry = exp.UTC()
	}

	var up, down, reporting int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FILTER (WHERE l.status = 'up'), COUNT(*) FILTER (WHERE l.status = 'down'), COUNT(*)
		FROM monitor_locations l LEFT JOIN probe_agents a ON a.id = l.agent_id
		WHERE l.monitor_id = $1 AND (l.agent_id IS NULL OR a.last_seen_at > NOW() - make_interval(secs => $2))
	`, m.ID, AgentOnlineWithin.Seconds()).Scan(&up, &down, &reporting); err != nil {
		return MonitorOutcome{}, err
	}
	// Some locations down while others haven't reported yet leaves it as it was.
	out.Status = out.Previous
	switch {
	case up > 0:
		out.Status = "up"
	case reporting == 0:
		out.Status = seen
	case down == reporting:
		out.Status = "down"
	}
	out.TellDown = out.Status == "down" && !told && !quiet
	out.TellUp = out.Status == "up" && told
	told = (told || out.TellDown) && !out.TellUp

	// The monitor's own latest numbers follow the check that speaks for its
	// status: any passing check, or a failing one once it is down.
	adopt := check.OK || out.Status == "down"

	if _, err := tx.ExecContext(ctx, `
		UPDATE monitors SET
			status = $2,
			last_checked_at = $3,
			last_status_change_at = CASE WHEN status = $2 THEN last_status_change_at ELSE $3 END,
			last_rtt_ms = CASE WHEN $9::boolean THEN $4::double precision ELSE last_rtt_ms END,
			last_error = CASE WHEN $9::boolean THEN $5 ELSE last_error END,
			last_status_code = CASE WHEN $9::boolean THEN $6::integer ELSE last_status_code END,
			tls_expires_at = COALESCE($7, tls_expires_at),
			tls_warned_expiry = $8,
			told_down = $10,
			-- The server moves its own monitors ahead when it claims them;
			-- agents run on their own clocks, so show when the next is due.
			next_run_at = CASE WHEN cloud THEN next_run_at ELSE $3::timestamptz + make_interval(secs => interval_seconds) END
		WHERE id = $1
	`, m.ID, out.Status, check.CheckedAt.UTC(), check.RttMs, check.Error, check.StatusCode, check.TLSExpiresAt, warnedExpiry, adopt, told); err != nil {
		return MonitorOutcome{}, err
	}
	if check.Ping {
		if _, err := tx.ExecContext(ctx, `
			UPDATE monitors SET last_ping_at = $2, ping_started_at = NULL,
				next_run_at = $2::timestamptz + make_interval(secs => interval_seconds + grace_seconds)
			WHERE id = $1`, m.ID, check.CheckedAt.UTC()); err != nil {
			return MonitorOutcome{}, err
		}
	}
	return out, tx.Commit()
}

// MonitorByHeartbeat finds the monitor a heartbeat address belongs to. It
// looks across workspaces, as the login role.
func (s *Store) MonitorByHeartbeat(ctx context.Context, token string) (Monitor, error) {
	if s == nil {
		return Monitor{}, errors.New("store is not available")
	}
	var m Monitor
	err := scanMonitor(s.db.QueryRowContext(ctx, `SELECT `+monitorColumns+` FROM monitors WHERE heartbeat_token = $1`, token), &m)
	if errors.Is(err, sql.ErrNoRows) {
		return Monitor{}, ErrMonitorNotFound
	}
	return m, err
}

// StartHeartbeat notes that a heartbeat's job began, so its finish can be timed.
func (s *Store) StartHeartbeat(ctx context.Context, m Monitor) error {
	if s == nil {
		return errors.New("store is not available")
	}
	_, err := s.db.ExecContext(ctx, `UPDATE monitors SET ping_started_at = NOW() WHERE id = $1 AND workspace_id = $2`, m.ID, m.WorkspaceID)
	return err
}

// GetMonitor returns one monitor without its checks or locations.
func (s *Store) GetMonitor(ctx context.Context, workspaceID, monitorID int64) (Monitor, error) {
	if s == nil {
		return Monitor{}, errors.New("store is not available")
	}
	tx, err := s.beginWorkspaceTx(ctx, workspaceID)
	if err != nil {
		return Monitor{}, err
	}
	defer func() { _ = tx.Rollback() }()
	var m Monitor
	err = scanMonitor(tx.QueryRowContext(ctx, `SELECT `+monitorColumns+` FROM monitors WHERE id = $1 AND workspace_id = $2`, monitorID, workspaceID), &m)
	if errors.Is(err, sql.ErrNoRows) {
		return Monitor{}, ErrMonitorNotFound
	}
	return m, err
}

// VersionAtLeast compares dotted versions such as 0.7.0.
func VersionAtLeast(version, want string) bool {
	var a, b [3]int
	if n, _ := fmt.Sscanf(strings.TrimPrefix(version, "v"), "%d.%d.%d", &a[0], &a[1], &a[2]); n == 0 {
		return false
	}
	_, _ = fmt.Sscanf(want, "%d.%d.%d", &b[0], &b[1], &b[2])
	return slices.Compare(a[:], b[:]) >= 0
}

// PruneMonitorChecks deletes checks older than the cutoff, across workspaces.
func (s *Store) PruneMonitorChecks(ctx context.Context, before time.Time) error {
	if s == nil {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM monitor_checks WHERE checked_at < $1`, before.UTC())
	return err
}

func validateMonitor(m *Monitor) error {
	if m.WorkspaceID <= 0 {
		return errors.New("workspace is required")
	}
	m.Protocol = strings.ToLower(strings.TrimSpace(m.Protocol))
	m.Target = strings.TrimSpace(m.Target)
	switch m.Protocol {
	case "ping":
		m.Port = nil
	case "tcpping":
		if m.Port == nil || *m.Port < 1 || *m.Port > 65535 {
			return errors.New("port must be between 1 and 65535")
		}
	case "http":
		m.Port = nil
		if !strings.HasPrefix(m.Target, "http://") && !strings.HasPrefix(m.Target, "https://") {
			return errors.New("target must be an http:// or https:// URL")
		}
	case "heartbeat":
		m.Port = nil
		m.Target = "heartbeat"
		if strings.TrimSpace(m.Name) == "" {
			return errors.New("name the job this heartbeat is for")
		}
	default:
		return errors.New("protocol must be ping, tcpping, http, or heartbeat")
	}
	if m.Protocol != "http" || m.HTTP.IsZero() {
		m.HTTP, m.HTTPHeaders = nil, ""
	}
	if m.Protocol != "http" {
		m.ExpectedStatus = nil
	} else if m.ExpectedStatus != nil && (*m.ExpectedStatus < 100 || *m.ExpectedStatus > 599) {
		return errors.New("expected status must be between 100 and 599")
	}
	if m.Target == "" {
		return errors.New("target is required")
	}
	m.Name = strings.TrimSpace(m.Name)
	if m.Name == "" {
		m.Name = m.Target
		if m.Port != nil {
			m.Name = fmt.Sprintf("%s:%d", m.Target, *m.Port)
		}
	}
	if len(m.Name) > 80 {
		return errors.New("name must be 80 characters or fewer")
	}
	if m.Protocol == "heartbeat" {
		if period := time.Duration(m.IntervalSeconds) * time.Second; period < MinHeartbeatPeriod || period > MaxHeartbeatPeriod {
			return errors.New("expect a heartbeat somewhere between every minute and every 31 days")
		}
		if grace := time.Duration(m.GraceSeconds) * time.Second; grace < 0 || grace > MaxHeartbeatGrace {
			return errors.New("a heartbeat can be up to 7 days late")
		}
	} else {
		m.GraceSeconds = 0
		if !slices.Contains(MonitorIntervals, m.IntervalSeconds) {
			return fmt.Errorf("interval must be one of %v seconds", MonitorIntervals)
		}
	}
	m.NotifyEmail = strings.TrimSpace(m.NotifyEmail)
	if m.NotifyEmail != "" {
		email, err := NormalizeEmail(m.NotifyEmail)
		if err != nil {
			return err
		}
		m.NotifyEmail = email
	}
	return nil
}

type monitorScanner interface {
	Scan(dest ...any) error
}

func scanMonitor(scanner monitorScanner, m *Monitor) error {
	var port sql.NullInt64
	var lastChecked, lastChange sql.NullTime
	var lastRtt sql.NullFloat64
	var expected, lastCode sql.NullInt64
	var tlsExpires, lastPing, pingStarted sql.NullTime
	var options []byte
	if err := scanner.Scan(
		&m.ID, &m.WorkspaceID, &m.UserID, &m.Name, &m.Protocol, &m.Target, &port,
		&m.IntervalSeconds, &m.NotifyEmail, &m.Enabled, &m.Status, &lastChecked,
		&lastChange, &lastRtt, &m.LastError, &m.NextRunAt, &m.CreatedAt,
		&expected, &lastCode, &tlsExpires, &m.Cloud,
		&options, &m.HTTPHeaders, &m.GraceSeconds, &m.HeartbeatToken, &lastPing, &pingStarted,
	); err != nil {
		return err
	}
	m.HTTP = nil
	if len(options) > 0 {
		m.HTTP = &httpcheck.Options{}
		if err := json.Unmarshal(options, m.HTTP); err != nil {
			return err
		}
	}
	m.LastPingAt, m.PingStartedAt = nil, nil
	if lastPing.Valid {
		m.LastPingAt = &lastPing.Time
	}
	if pingStarted.Valid {
		m.PingStartedAt = &pingStarted.Time
	}
	m.ExpectedStatus = nullIntPtr(expected)
	m.LastStatusCode = nullIntPtr(lastCode)
	m.TLSExpiresAt = nil
	if tlsExpires.Valid {
		t := tlsExpires.Time
		m.TLSExpiresAt = &t
	}
	m.Port = nil
	if port.Valid {
		v := int(port.Int64)
		m.Port = &v
	}
	m.LastCheckedAt = nil
	if lastChecked.Valid {
		t := lastChecked.Time
		m.LastCheckedAt = &t
	}
	m.LastStatusChangeAt = nil
	if lastChange.Valid {
		t := lastChange.Time
		m.LastStatusChangeAt = &t
	}
	m.LastRttMs = nil
	if lastRtt.Valid {
		v := lastRtt.Float64
		m.LastRttMs = &v
	}
	return nil
}

func nullIntPtr(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	n := int(v.Int64)
	return &n
}
