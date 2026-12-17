package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"qnetward/internal/engine/httpcheck"
	"qnetward/internal/store"
)

const (
	// defaultHeartbeatGrace is how late a job may be when nobody said.
	defaultHeartbeatGrace = 5 * 60
	// heartbeatMaxRun is the longest run that is timed from start to finish.
	heartbeatMaxRun = 7 * 24 * time.Hour
)

// completeMonitor fills in what a save needs from the stored monitor: settings
// the request left out, header values it only named, and a heartbeat's address.
func (srv *Server) completeMonitor(ctx context.Context, m *store.Monitor, req monitorRequest) error {
	var old store.Monitor
	if m.ID != 0 {
		var err error
		if old, err = srv.store.GetMonitor(ctx, m.WorkspaceID, m.ID); err != nil {
			return err
		}
	}
	switch m.Protocol {
	case "heartbeat":
		token, _, err := generateOpaqueToken()
		if err != nil {
			return err
		}
		m.HeartbeatToken = token // only used when there isn't one yet
		switch {
		case req.GraceSeconds != nil:
			m.GraceSeconds = *req.GraceSeconds
		case old.Protocol == "heartbeat":
			m.GraceSeconds = old.GraceSeconds
		default:
			m.GraceSeconds = defaultHeartbeatGrace
		}
	case "http":
		given := req.HTTP
		if given == nil {
			given = old.HTTP
		}
		if given == nil {
			return nil
		}
		if err := given.Normalize(); err != nil {
			return err
		}
		values := map[string]string{}
		var stored map[string]string
		for _, h := range given.Headers {
			if h.Value != "" {
				values[h.Name] = h.Value
				continue
			}
			if stored == nil {
				var err error
				if stored, err = srv.openHeaders(old.HTTPHeaders); err != nil {
					return err
				}
			}
			value, ok := stored[h.Name]
			if !ok {
				return fmt.Errorf("enter a value for the %s header", h.Name)
			}
			// Stored values are never shown, so they can't be sent to a new
			// address by someone who doesn't know them.
			if !httpcheck.SameOrigin(old.Target, m.Target) {
				return fmt.Errorf("the monitor now goes to another site, so enter the %s header's value again", h.Name)
			}
			values[h.Name] = value
		}
		m.HTTP = given.WithoutValues()
		// Sealing again would look like a change when nothing changed.
		if len(values) > 0 {
			if before, err := srv.openHeaders(old.HTTPHeaders); err == nil && sameValues(before, values) {
				m.HTTPHeaders = old.HTTPHeaders
				return nil
			}
			raw, _ := json.Marshal(values)
			sealed, err := srv.secrets.Seal(string(raw))
			if err != nil {
				return errors.New("couldn't protect the header values")
			}
			m.HTTPHeaders = sealed
		}
	}
	return nil
}

func sameValues(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func (srv *Server) openHeaders(sealed string) (map[string]string, error) {
	values := map[string]string{}
	if sealed == "" {
		return values, nil
	}
	plain, err := srv.secrets.Open(sealed)
	if err == nil {
		err = json.Unmarshal([]byte(plain), &values)
	}
	if err != nil {
		return nil, errors.New("couldn't read the saved header values; enter them again")
	}
	return values, nil
}

// openHTTPOptions returns a monitor's request settings with header values, for
// running it. They must not be shown to anyone.
func (srv *Server) openHTTPOptions(m store.Monitor) (*httpcheck.Options, error) {
	if m.HTTP == nil {
		return nil, nil
	}
	values, err := srv.openHeaders(m.HTTPHeaders)
	if err != nil {
		return nil, err
	}
	o := m.HTTP.WithoutValues()
	for i := range o.Headers {
		o.Headers[i].Value = values[o.Headers[i].Name]
	}
	return o, nil
}

func (srv *Server) fillHeartbeatURL(m *store.Monitor) {
	if m.HeartbeatToken != "" {
		m.HeartbeatURL = strings.TrimRight(strings.TrimSpace(srv.publicBaseURL), "/") + "/api/heartbeat/" + m.HeartbeatToken
	}
}

// handleHeartbeatPing is what a job calls when it finishes, with no login: the
// address is the secret. /start marks the beginning of a run, /fail a failure,
// and /<exit code> whichever the code says.
func (srv *Server) handleHeartbeatPing(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost:
	default:
		writeJSON(w, http.StatusMethodNotAllowed, apiError{Error: "method not allowed"})
		return
	}
	if srv.store == nil {
		writeJSON(w, http.StatusServiceUnavailable, apiError{Error: "storage not available"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	signal := strings.ToLower(r.PathValue("signal"))
	problem := ""
	switch signal {
	case "", "start", "0":
	case "fail":
		problem = "the job reported a failure"
	default:
		code, err := strconv.Atoi(signal)
		if err != nil || code < 0 || code > 255 {
			writeJSON(w, http.StatusNotFound, apiError{Error: "end the address with nothing, /start, /fail, or an exit code"})
			return
		}
		problem = fmt.Sprintf("the job failed with exit code %d", code)
	}
	// Many jobs can share one address at midnight, so this is generous.
	if !srv.enforceRateLimit(w, r, "heartbeat", "", rateLimitConfig{Limit: 600, Window: time.Minute}) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	m, err := srv.store.MonitorByHeartbeat(ctx, r.PathValue("token"))
	if errors.Is(err, store.ErrMonitorNotFound) {
		writeJSON(w, http.StatusNotFound, apiError{Error: "no heartbeat has this address"})
		return
	}
	if err != nil {
		log.Printf("looking up a heartbeat failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, apiError{Error: "couldn't record the heartbeat, try again"})
		return
	}
	if !m.Enabled {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "paused": true})
		return
	}
	if allowed, retry := srv.authLimiter.Allow(fmt.Sprintf("heartbeat-monitor|%d", m.ID), rateLimitConfig{Limit: 20, Window: time.Minute}); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
		writeJSON(w, http.StatusTooManyRequests, apiError{Error: "this heartbeat is called too often"})
		return
	}
	if signal == "start" {
		err = srv.store.StartHeartbeat(ctx, m)
		if err == nil {
			srv.events.publish(m.WorkspaceID, liveEvent{Type: "monitor.check", MonitorID: m.ID, Status: m.Status})
		}
	} else {
		check := store.MonitorCheck{CheckedAt: time.Now(), OK: problem == "", Error: problem, Ping: true}
		if !check.OK {
			check.LossPercent = 100
		}
		if began := m.PingStartedAt; began != nil && check.CheckedAt.After(*began) && check.CheckedAt.Sub(*began) < heartbeatMaxRun {
			ms := float64(check.CheckedAt.Sub(*began)) / float64(time.Millisecond)
			check.RttMs = &ms
		}
		err = srv.recordMonitorCheck(m, check, nil)
	}
	if err != nil {
		log.Printf("recording heartbeat for monitor %d failed: %v", m.ID, err)
		writeJSON(w, http.StatusInternalServerError, apiError{Error: "couldn't record the heartbeat, try again"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// missedHeartbeat records that a job's call is overdue. The claim that led here
// moved the next deadline one period on, so a job that stays silent is
// recorded once per period.
func (srv *Server) missedHeartbeat(m store.Monitor) {
	if m.LastPingAt == nil {
		return
	}
	const layout = "2 Jan 15:04"
	problem := fmt.Sprintf("no call since %s UTC, expected every %s", m.LastPingAt.UTC().Format(layout), spanText(time.Duration(m.IntervalSeconds)*time.Second))
	if m.PingStartedAt != nil && m.PingStartedAt.After(*m.LastPingAt) {
		problem = fmt.Sprintf("started %s UTC and never finished", m.PingStartedAt.UTC().Format(layout))
	}
	check := store.MonitorCheck{CheckedAt: time.Now(), LossPercent: 100, Error: problem, Missed: true}
	err := srv.recordMonitorCheck(m, check, nil)
	if err != nil && !errors.Is(err, store.ErrPingArrived) && !errors.Is(err, store.ErrMonitorNotFound) {
		log.Printf("recording missed heartbeat for monitor %d failed: %v", m.ID, err)
	}
}

// spanText words a period after "every": day, 6 hours, 90 minutes.
func spanText(d time.Duration) string {
	for _, u := range []struct {
		name string
		size time.Duration
	}{{"day", 24 * time.Hour}, {"hour", time.Hour}, {"minute", time.Minute}, {"second", time.Second}} {
		if d >= u.size && d%u.size == 0 {
			if n := d / u.size; n > 1 {
				return fmt.Sprintf("%d %ss", n, u.name)
			}
			return u.name
		}
	}
	return d.String()
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
