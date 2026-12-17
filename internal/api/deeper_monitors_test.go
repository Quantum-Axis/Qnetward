package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"qnetward/internal/store"
)

func decodeBody[T any](t *testing.T, rr *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil {
		t.Fatalf("%v in %s", err, rr.Body.String())
	}
	return v
}

func TestHTTPMonitorSendsAndChecks(t *testing.T) {
	st := installTestStore(t)
	q := newQuietSetup(t, st)
	status := "ok"
	var seen string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		time.Sleep(20 * time.Millisecond)
		seen = r.Method + " " + r.Header.Get("Authorization") + " " + string(body)
		fmt.Fprintf(w, `{"data":{"status":%q}}`, status)
	}))
	defer api.Close()
	save := func(id int64, target, http string, want int) *httptest.ResponseRecorder {
		t.Helper()
		return q.call(testSrv.handleMonitors, "POST", "/api/monitors", fmt.Sprintf(`{"id":%d,"name":"API","protocol":"http","target":%q,"interval_seconds":60%s}`, id, target, http), want)
	}
	const settings = `,"http":{"method":"POST","headers":[{"name":"authorization"%s}],"body":"{\"q\":1}","checks":[{"kind":"json","path":"data.status","op":"equals","value":"ok"}]}`

	save(0, api.URL, fmt.Sprintf(settings, ""), http.StatusBadRequest) // no value for the header
	save(0, api.URL, `,"http":{"method":"BREW"}`, http.StatusBadRequest)
	rr := save(0, api.URL, fmt.Sprintf(settings, `,"value":"Bearer hush"`), http.StatusCreated)
	if strings.Contains(rr.Body.String(), "hush") || !strings.Contains(rr.Body.String(), "Authorization") {
		t.Fatalf("header names are shown, values never: %s", rr.Body.String())
	}
	id := decodeBody[store.Monitor](t, rr).ID
	load := func() store.Monitor {
		t.Helper()
		m, err := st.GetMonitor(context.Background(), q.monitor.WorkspaceID, id)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	run := func() store.MonitorCheck {
		t.Helper()
		testSrv.checkMonitor(context.Background(), load())
		for _, m := range decodeBody[[]store.Monitor](t, q.call(testSrv.handleMonitors, "GET", "/api/monitors", "", 200)) {
			if m.ID == id {
				return m.RecentChecks[len(m.RecentChecks)-1]
			}
		}
		t.Fatal("the monitor is gone")
		return store.MonitorCheck{}
	}

	if c := run(); !c.OK || c.Timing == nil || c.Timing.Wait <= 0 || seen != `POST Bearer hush {"q":1}` {
		t.Fatalf("a right answer is up and timed: %+v, sent %q", c, seen)
	}
	status = "degraded"
	if c := run(); c.OK || c.Error != `data.status is "degraded", expected "ok"` || c.StatusCode == nil || *c.StatusCode != 200 {
		t.Fatalf("a 200 with the wrong content is down: %+v", c)
	}
	q.expect("alerted once", "API is down")

	// Pausing and renaming from an older client leaves the settings alone, and
	// so does sending the header without its value.
	before := load()
	save(id, api.URL, "", http.StatusOK)
	save(id, api.URL, fmt.Sprintf(settings, ""), http.StatusOK)
	if m := load(); m.HTTPHeaders != before.HTTPHeaders || m.HTTP == nil || m.HTTP.Method != "POST" {
		t.Fatalf("settings were lost: %+v", m.HTTP)
	}
	// A stored value can't be sent to a place its owner didn't choose.
	save(id, "https://elsewhere.example.com", "", http.StatusBadRequest)
	// The same URL with another request is another monitor; the same request isn't.
	save(0, api.URL, "", http.StatusCreated)
	save(0, api.URL, "", http.StatusConflict)

	save(id, api.URL+"/v2", `,"http":{}`, http.StatusOK)
	if m := load(); m.HTTP != nil || m.HTTPHeaders != "" {
		t.Fatalf("empty settings go back to a plain GET: %+v", m)
	}
}

func TestHeartbeatMonitor(t *testing.T) {
	st := installTestStore(t)
	q := newQuietSetup(t, st)
	q.call(testSrv.handleMonitors, "POST", "/api/monitors", `{"protocol":"heartbeat","interval_seconds":86400}`, http.StatusBadRequest) // unnamed
	q.call(testSrv.handleMonitors, "POST", "/api/monitors", `{"name":"x","protocol":"heartbeat","interval_seconds":5}`, http.StatusBadRequest)
	m := decodeBody[store.Monitor](t, q.call(testSrv.handleMonitors, "POST", "/api/monitors", `{"name":"Nightly backup","protocol":"heartbeat","interval_seconds":86400,"grace_seconds":3600}`, http.StatusCreated))
	again := decodeBody[store.Monitor](t, q.call(testSrv.handleMonitors, "POST", "/api/monitors", `{"name":"Cleanup","protocol":"heartbeat","interval_seconds":3600}`, http.StatusCreated))
	_, token, _ := strings.Cut(m.HeartbeatURL, "/api/heartbeat/")
	if len(token) < 40 || m.HeartbeatURL == again.HeartbeatURL || again.GraceSeconds != 300 {
		t.Fatalf("each heartbeat has its own address: %q %q", m.HeartbeatURL, again.HeartbeatURL)
	}
	ping := func(signal string, want int) {
		t.Helper()
		req := httptest.NewRequest("GET", "/", nil)
		req.SetPathValue("token", token)
		req.SetPathValue("signal", signal)
		rr := httptest.NewRecorder()
		testSrv.handleHeartbeatPing(rr, req)
		if rr.Code != want {
			t.Fatalf("ping %q: %d %s", signal, rr.Code, rr.Body.String())
		}
	}
	load := func() store.Monitor {
		t.Helper()
		got, err := st.GetMonitor(context.Background(), q.monitor.WorkspaceID, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	testSrv.missedHeartbeat(load())
	if got := load(); got.Status != "pending" {
		t.Fatalf("nothing is missed before the first call: %s", got.Status)
	}
	ping("start", 200)
	if load().PingStartedAt == nil {
		t.Fatal("a started job shows as running")
	}
	ping("", 200)
	got := load()
	due := got.LastPingAt.Add(25 * time.Hour)
	if got.Status != "up" || got.PingStartedAt != nil || got.LastRttMs == nil || got.NextRunAt.Sub(due).Abs() > time.Second {
		t.Fatalf("finished, timed, and due again in a day and an hour: %+v", got)
	}
	q.expect("first call is no news")

	ping("2", 200)
	if got := load(); got.Status != "down" || got.LastError != "the job failed with exit code 2" {
		t.Fatalf("a failed job is down at once: %s %q", got.Status, got.LastError)
	}
	q.expect("failure", "Nightly backup didn't complete")
	if open := q.open(); len(open) != 1 || open[0].Title != "Nightly backup didn't complete" {
		t.Fatalf("open alerts: %+v", open)
	}
	ping("0", 200)
	q.expect("success", "Nightly backup completed again")

	// The call that arrives while a miss is being recorded wins.
	stale := load()
	ping("", 200)
	if err := testSrv.recordMonitorCheck(stale, store.MonitorCheck{CheckedAt: time.Now(), Missed: true, Error: "late"}, nil); !errors.Is(err, store.ErrPingArrived) {
		t.Fatalf("a late miss: %v", err)
	}
	testSrv.missedHeartbeat(load())
	if got := load(); got.Status != "down" || !strings.HasPrefix(got.LastError, "no call since ") || !strings.HasSuffix(got.LastError, "expected every day") {
		t.Fatalf("missed: %s %q", got.Status, got.LastError)
	}
	q.expect("missed", "Nightly backup didn't complete")

	// Pausing stops the clock, and resuming gives the job a full period.
	save := func(enabled bool) {
		q.call(testSrv.handleMonitors, "POST", "/api/monitors", fmt.Sprintf(`{"id":%d,"name":"Nightly backup","protocol":"heartbeat","interval_seconds":86400,"enabled":%v}`, m.ID, enabled), 200)
	}
	save(false)
	ping("", 200)
	if load().Status != "down" {
		t.Fatal("a paused heartbeat records nothing")
	}
	save(true)
	if got := load(); time.Until(got.NextRunAt) < 24*time.Hour || got.GraceSeconds != 3600 || got.HeartbeatToken != token {
		t.Fatalf("resumed: next %s, %+v", got.NextRunAt, got)
	}
	ping("nonsense", 404)
	token = "wrong"
	ping("", 404)
	q.call(testSrv.handleMonitorRun, "POST", fmt.Sprintf("/api/monitors/run?id=%d", m.ID), "", http.StatusBadRequest)
}

func TestHeartbeatSpans(t *testing.T) {
	for d, want := range map[time.Duration]string{24 * time.Hour: "day", 7 * 24 * time.Hour: "7 days", 90 * time.Minute: "90 minutes", time.Hour: "hour", 5 * time.Minute: "5 minutes"} {
		if got := spanText(d); got != want {
			t.Errorf("%s: got %q, want %q", d, got, want)
		}
	}
}
