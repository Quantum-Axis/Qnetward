package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qnetward/internal/store"
)

// A website that can be told how to answer, a monitor on it, and a webhook
// that remembers what it was sent.
type quietSetup struct {
	t         *testing.T
	cookie    *http.Cookie
	monitor   store.Monitor
	failNext  atomic.Int32 // how many requests fail from here; -1 for all
	mu        sync.Mutex
	delivered []string
}

func newQuietSetup(t *testing.T, st *store.Store) *quietSetup {
	t.Helper()
	user, cookie := issueTestSession(t, st)
	q := &quietSetup{t: t, cookie: cookie}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n := q.failNext.Load(); n != 0 {
			if n > 0 {
				q.failNext.Add(-1)
			}
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	t.Cleanup(site.Close)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			Title string `json:"title"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		q.mu.Lock()
		q.delivered = append(q.delivered, m.Title)
		q.mu.Unlock()
	}))
	t.Cleanup(hook.Close)
	q.call(testSrv.handleChannels, http.MethodPost, "/api/workspace/channels", fmt.Sprintf(`{"kind":"webhook","name":"Ops","url":%q,"events":["monitors"]}`, hook.URL), 0)
	rr := q.call(testSrv.handleMonitors, http.MethodPost, "/api/monitors", fmt.Sprintf(`{"name":"Shop","protocol":"http","target":%q,"interval_seconds":60}`, site.URL), 0)
	if err := json.Unmarshal(rr.Body.Bytes(), &q.monitor); err != nil {
		t.Fatal(err)
	}
	q.monitor.WorkspaceID, q.monitor.UserID = testWorkspaceID(t, st, user.ID), user.ID
	return q
}

// call runs a request and expects status, or any success when it is 0.
func (q *quietSetup) call(h http.HandlerFunc, method, path, body string, status int) *httptest.ResponseRecorder {
	q.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.AddCookie(q.cookie)
	rr := httptest.NewRecorder()
	h(rr, req)
	if (status == 0 && rr.Code >= 300) || (status != 0 && rr.Code != status) {
		q.t.Fatalf("%s %s %s: got %d %s", method, path, body, rr.Code, rr.Body.String())
	}
	return rr
}

func (q *quietSetup) check(step string, fail int32, want ...string) store.Monitor {
	q.t.Helper()
	q.failNext.Store(fail)
	testSrv.checkMonitor(context.Background(), q.monitor)
	q.expect(step, want...)
	return listMonitor(q.t, q.cookie)
}

func (q *quietSetup) expect(step string, want ...string) {
	q.t.Helper()
	testSrv.background.Wait()
	q.mu.Lock()
	defer q.mu.Unlock()
	if !slices.Equal(q.delivered, want) {
		q.t.Fatalf("%s: got %q, want %q", step, q.delivered, want)
	}
	q.delivered = nil
}

func (q *quietSetup) open() []store.OpenAlert {
	q.t.Helper()
	var out struct {
		Alerts []store.OpenAlert `json:"alerts"`
	}
	if err := json.Unmarshal(q.call(testSrv.handleOpenAlerts, http.MethodGet, "/api/alerts/open", "", 0).Body.Bytes(), &out); err != nil {
		q.t.Fatal(err)
	}
	return out.Alerts
}

func TestFailuresAreConfirmed(t *testing.T) {
	q := newQuietSetup(t, installTestStore(t))
	q.check("up", 0)
	m := q.check("a blip is tried again and passes", 2)
	last := m.RecentChecks[len(m.RecentChecks)-1]
	if m.Status != "up" || !last.OK || last.Attempts != 3 {
		t.Fatalf("a blip leaves the monitor up and says it took 3 tries: %s %+v", m.Status, last)
	}
	m = q.check("three failures are an outage", -1, "Shop is down")
	if m.Status != "down" || m.RecentChecks[len(m.RecentChecks)-1].Attempts != 3 {
		t.Fatalf("down after 3 tries: %+v", m)
	}
	q.monitor.CloudDown = true
	m = q.check("still down", -1)
	if got := m.RecentChecks[len(m.RecentChecks)-1].Attempts; got != 1 {
		t.Fatalf("a monitor that is already down isn't checked extra, got %d tries", got)
	}
	q.check("back", 0, "Shop is back up")
}

func TestMaintenanceIsQuiet(t *testing.T) {
	st := installTestStore(t)
	q := newQuietSetup(t, st)
	other := newQuietSetup(t, st)
	q.check("up", 0)
	now := time.Now().UTC()
	window := func(id int64, start, end time.Time, scope string) string {
		return fmt.Sprintf(`{"id":%d,"title":"Database upgrade","starts_at":%q,"ends_at":%q,%s}`, id, start.Format(time.RFC3339), end.Format(time.RFC3339), scope)
	}
	mine := fmt.Sprintf(`"monitor_ids":[%d]`, q.monitor.ID)
	for _, bad := range []string{
		window(0, now, now.Add(-time.Hour), mine),
		window(0, now.Add(-2*time.Hour), now.Add(-time.Hour), mine),
		window(0, now, now.Add(time.Hour), `"monitor_ids":[]`),
		window(0, now, now.Add(25*time.Hour), mine+`,"repeats":"daily"`),
		window(0, now, now.Add(time.Hour), fmt.Sprintf(`"monitor_ids":[%d]`, other.monitor.ID)),
	} {
		q.call(testSrv.handleMaintenance, http.MethodPost, "/api/maintenance", bad, http.StatusBadRequest)
	}
	var w store.MaintenanceWindow
	_ = json.Unmarshal(q.call(testSrv.handleMaintenance, http.MethodPost, "/api/maintenance", window(0, now.Add(-time.Hour), now.Add(time.Hour), mine), http.StatusCreated).Body.Bytes(), &w)
	if !w.Active {
		t.Fatalf("the window is running: %+v", w)
	}
	slug := fmt.Sprintf("shop-%d", now.UnixNano())
	q.call(testSrv.handleStatusPages, http.MethodPost, "/api/status-pages", fmt.Sprintf(`{"slug":%q,"title":"Shop","published":true,"monitors":[{"monitor_id":%d}]}`, slug, q.monitor.ID), 0)

	m := q.check("down during maintenance is quiet", -1)
	if m.Status != "down" || !m.Maintenance || m.Uptime24h == nil || *m.Uptime24h != 100 {
		t.Fatalf("it shows as down, but doesn't cost uptime: %s maintenance=%v uptime=%v", m.Status, m.Maintenance, m.Uptime24h)
	}
	if got := q.open(); len(got) != 0 {
		t.Fatalf("planned work isn't an open alert: %+v", got)
	}
	page, err := st.GetPublicStatusPage(context.Background(), slug)
	if err != nil {
		t.Fatal(err)
	}
	if page.Components[0].Status != "maintenance" || overallStatus(page.Components) != "maintenance" || len(page.Maintenance) != 1 || !page.Maintenance[0].Active || page.Maintenance[0].Components[0] != "Shop" {
		t.Fatalf("visitors see the maintenance: %+v", page)
	}

	q.call(testSrv.handleMaintenance, http.MethodPost, "/api/maintenance", window(w.ID, now.Add(-time.Hour), now.Add(-time.Second), mine), http.StatusOK)
	q.check("still down when it ends", -1, "Shop is down")
	q.check("told once", -1)
	q.check("back", 0, "Shop is back up")

	q.call(testSrv.handleMaintenance, http.MethodPost, "/api/maintenance", window(0, now.Add(-time.Hour), now.Add(time.Hour), `"everything":true,"public":false`), 0)
	q.check("everything covers every monitor", -1)
	q.check("down and up inside a window says nothing at all", 0)
	if other.call(testSrv.handleMaintenance, http.MethodGet, "/api/maintenance", "", 0); strings.Contains(other.call(testSrv.handleMaintenance, http.MethodGet, "/api/maintenance", "", 0).Body.String(), "Database upgrade") {
		t.Fatal("another workspace must not see the windows")
	}
	other.call(testSrv.handleMaintenance, http.MethodDelete, fmt.Sprintf("/api/maintenance?id=%d", w.ID), "", http.StatusNotFound)
	q.call(testSrv.handleMaintenance, http.MethodDelete, fmt.Sprintf("/api/maintenance?id=%d", w.ID), "", 0)
}

func TestAckAndSnooze(t *testing.T) {
	st := installTestStore(t)
	q := newQuietSetup(t, st)
	ctx := context.Background()
	key := fmt.Sprintf("monitor:%d", q.monitor.ID)
	act := func(action string, status int) {
		t.Helper()
		q.call(testSrv.handleOpenAlerts, http.MethodPost, "/api/alerts/open", fmt.Sprintf(`{"key":%q,%s}`, key, action), status)
	}
	act(`"action":"ack"`, http.StatusNotFound) // nothing is wrong yet
	q.check("down", -1, "Shop is down")
	got := q.open()
	if len(got) != 1 || got[0].Key != key || got[0].AckedAt != nil || got[0].Group != "monitors" {
		t.Fatalf("open alerts: %+v", got)
	}
	act(`"action":"ack"`, 0)
	act(`"action":"ack"`, 0)
	testSrv.background.Wait()
	q.mu.Lock()
	if len(q.delivered) != 1 || !strings.HasSuffix(q.delivered[0], " is looking into it") {
		t.Fatalf("the team hears once who is on it: %q", q.delivered)
	}
	q.delivered = nil
	q.mu.Unlock()
	if got := q.open(); got[0].AckedAt == nil || got[0].AckedBy == "" {
		t.Fatalf("acked: %+v", got)
	}
	q.check("back", 0, "Shop is back up")
	time.Sleep(time.Second)
	q.check("down again", -1, "Shop is down")
	if got := q.open(); got[0].AckedAt != nil {
		t.Fatalf("a new outage starts with nobody on it: %+v", got)
	}

	act(`"action":"snooze","minutes":1`, http.StatusBadRequest)
	act(`"action":"snooze","minutes":60`, 0)
	q.check("flapping while snoozed is quiet", 0)
	if got := q.open(); len(got) != 1 || !got[0].Resolved || got[0].SnoozedUntil == nil {
		t.Fatalf("a snoozed subject stays listed so it can be woken: %+v", got)
	}
	q.check("quiet both ways", -1)
	soon := func() {
		t.Helper()
		if err := st.SnoozeAlert(ctx, q.monitor.WorkspaceID, q.monitor.UserID, store.OpenAlert{Key: key, Title: "Shop is down"}, time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1500 * time.Millisecond)
		testSrv.watchSnoozes(ctx)
	}
	soon()
	q.expect("the snooze ran out on an open problem", "Still open: Shop is down")
	testSrv.watchSnoozes(ctx)
	q.expect("said once")
	act(`"action":"snooze","minutes":60`, 0)
	q.check("comes back while snoozed", 0)
	soon()
	q.expect("the snooze ran out on a solved one", "Resolved: Shop is down")
	q.check("and alerts work again", -1, "Shop is down")
}

// One breach short of the rule's streak sends nothing, not even a recovery,
// and reminders stop once someone is on it.
func TestAlertRuleStreakAndAck(t *testing.T) {
	st := installTestStore(t)
	user, _ := issueTestSession(t, st)
	ws := testWorkspaceID(t, st, user.ID)
	ctx := context.Background()
	limit := 50.0
	rule, err := st.SaveAlertRule(ctx, store.AlertRule{WorkspaceID: ws, UserID: user.ID, Name: "Loss", Protocol: "ping", Target: "1.1.1.1", RecipientEmail: user.Email,
		LossThresholdPercent: &limit, ConsecutiveBreaches: 2, CooldownMinutes: 1, NotifyOnRecovery: true, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	run := func(step string, loss float64, want string) {
		t.Helper()
		got, err := st.EvaluateAlertRules(ctx, ws, "ping", "1.1.1.1", 0, store.AlertSample{LossPercent: loss, Sent: 3, Recv: 1})
		if err != nil {
			t.Fatal(err)
		}
		state := ""
		for _, d := range got {
			switch {
			case d.Recovered:
				state = "recovered"
			case d.Triggered:
				state = "triggered"
			}
		}
		if state != want {
			t.Fatalf("%s: got %q, want %q", step, state, want)
		}
	}
	run("first breach", 100, "")
	run("over before it counted", 0, "")
	run("first breach", 100, "")
	run("second breach", 100, "triggered")
	run("within the cooldown", 100, "")
	open, err := st.OpenAlerts(ctx, ws)
	if err != nil || len(open) != 1 || open[0].Key != fmt.Sprintf("rule:%d", rule.ID) {
		t.Fatalf("open: %+v %v", open, err)
	}
	if err := st.AckAlert(ctx, ws, user.ID, open[0], true); err != nil {
		t.Fatal(err)
	}
	if on, err := st.RuleAcked(ctx, ws, rule.ID); err != nil || !on {
		t.Fatalf("acked: %v %v", on, err)
	}
	run("over", 0, "recovered")
	run("again", 100, "")
	run("again, confirmed", 100, "triggered")
	if on, _ := st.RuleAcked(ctx, ws, rule.ID); on {
		t.Fatal("the ack was for the last time")
	}
}
