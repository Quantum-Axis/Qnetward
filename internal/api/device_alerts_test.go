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
	"testing"
	"time"

	"qnetward/internal/store"
)

// Two failed polls make a device unreachable, and only watched interfaces
// alert. Each problem is told once, and once more when it clears.
func TestDeviceAlerts(t *testing.T) {
	st := installTestStore(t)
	_, cookie := issueTestSession(t, st)

	var mu sync.Mutex
	var got []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			Event string `json:"event"`
			Title string `json:"title"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		got = append(got, m.Event+" | "+m.Title)
		mu.Unlock()
	}))
	defer hook.Close()

	call := func(handler http.HandlerFunc, method, path, secret, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if secret != "" {
			req.Header.Set("Authorization", "Bearer "+secret)
		} else {
			req.AddCookie(cookie)
		}
		rr := httptest.NewRecorder()
		handler(rr, req)
		return rr
	}
	if rr := call(testSrv.handleChannels, http.MethodPost, "/api/workspace/channels", "", fmt.Sprintf(`{"kind":"webhook","name":"Ops","url":%q,"events":["devices"]}`, hook.URL)); rr.Code >= 300 {
		t.Fatalf("channel: %d %s", rr.Code, rr.Body.String())
	}
	var created agentCreateResponse
	_ = json.Unmarshal(call(testSrv.handleAgents, http.MethodPost, "/api/agents", "", `{"name":"office"}`).Body.Bytes(), &created)
	var enrolled struct {
		Secret string `json:"secret"`
	}
	enroll := httptest.NewRequest(http.MethodPost, "/api/agent/enroll", strings.NewReader(fmt.Sprintf(`{"token":%q}`, created.EnrollToken)))
	rec := httptest.NewRecorder()
	testSrv.handleAgentEnroll(rec, enroll)
	_ = json.Unmarshal(rec.Body.Bytes(), &enrolled)

	type device struct {
		ID               int64    `json:"id"`
		AlertUnreachable bool     `json:"alert_unreachable"`
		AlertInterfaces  []string `json:"alert_interfaces"`
		Alerts           []struct {
			Interface string `json:"interface"`
		} `json:"alerts"`
	}
	save := func(extra string) device {
		t.Helper()
		rr := call(testSrv.handleDevices, http.MethodPost, "/api/devices", "", fmt.Sprintf(`{"name":"core","address":"10.0.0.2","version":"2c","agent_id":%d%s}`, created.Agent.ID, extra))
		if rr.Code >= 300 {
			t.Fatalf("save: %d %s", rr.Code, rr.Body.String())
		}
		var d device
		_ = json.Unmarshal(rr.Body.Bytes(), &d)
		return d
	}
	dev := save(`,"community":"public","alert_interfaces":["Gi1"," Gi1 "]`)
	if !dev.AlertUnreachable || !slices.Equal(dev.AlertInterfaces, []string{"Gi1"}) {
		t.Fatalf("new devices alert when unreachable, and names are tidied: %+v", dev)
	}

	at := time.Now().UTC().Truncate(time.Second).Add(-30 * time.Minute)
	// poll sends one sample and checks which alerts it raised.
	poll := func(step, gi1 string, want ...string) {
		t.Helper()
		at = at.Add(time.Minute)
		body := `"reachable":false,"error":"no answer"`
		if gi1 != "" {
			admin := "up"
			if gi1 == "disabled" {
				admin, gi1 = "down", "down"
			}
			// Gi2 is always down, but nobody watches it.
			body = fmt.Sprintf(`"reachable":true,"interfaces":[{"index":1,"name":"Gi1","alias":"uplink","admin":%q,"oper":%q},{"index":2,"name":"Gi2","admin":"up","oper":"down"}]`, admin, gi1)
		}
		if gi1 == "empty" {
			body = `"reachable":true,"interfaces":[]`
		}
		rr := call(testSrv.handleAgentDevices, http.MethodPost, "/api/agent/devices", enrolled.Secret, fmt.Sprintf(`{"samples":[{"device_id":%d,"at":%q,%s}]}`, dev.ID, at.Format(time.RFC3339), body))
		if !strings.Contains(rr.Body.String(), `"accepted": 1`) {
			t.Fatalf("%s: %s", step, rr.Body.String())
		}
		testSrv.background.Wait()
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(got, want) {
			t.Fatalf("%s: got %q, want %q", step, got, want)
		}
		got = nil
	}

	poll("healthy", "up")
	poll("one miss is not an outage", "")
	poll("back before the second miss", "up")
	poll("first miss", "")
	poll("second miss", "", "device.unreachable | core is unreachable")
	poll("still down stays quiet", "")
	poll("back", "up", "device.recovered | core is reachable again")

	poll("a blip", "down")
	poll("blip over", "up")
	poll("link lost", "down")
	poll("link still lost", "down", "interface.down | core: Gi1 is down")
	poll("an empty list says nothing", "empty")
	poll("still lost", "down")

	var list struct {
		Devices []device `json:"devices"`
	}
	_ = json.Unmarshal(call(testSrv.handleDevices, http.MethodGet, "/api/devices", "", "").Body.Bytes(), &list)
	if len(list.Devices) != 1 || len(list.Devices[0].Alerts) != 1 || list.Devices[0].Alerts[0].Interface != "Gi1" {
		t.Fatalf("the list shows what is firing: %+v", list.Devices)
	}
	poll("link back", "up", "interface.recovered | core: Gi1 is back up")

	poll("lost again", "down")
	poll("confirmed", "down", "interface.down | core: Gi1 is down")
	poll("turned off on purpose", "disabled", "interface.recovered | core: Gi1 was turned off")

	// An older client that doesn't know about alerts keeps the settings.
	if d := save(fmt.Sprintf(`,"id":%d`, dev.ID)); !d.AlertUnreachable || !slices.Equal(d.AlertInterfaces, []string{"Gi1"}) {
		t.Fatalf("leaving alerts out keeps them: %+v", d)
	}
	poll("down", "down")
	poll("down for good", "down", "interface.down | core: Gi1 is down")
	if d := save(fmt.Sprintf(`,"id":%d,"alert_interfaces":[],"alert_unreachable":false`, dev.ID)); len(d.AlertInterfaces) != 0 || d.AlertUnreachable {
		t.Fatalf("alerts can be switched off: %+v", d)
	}
	list.Devices = nil
	_ = json.Unmarshal(call(testSrv.handleDevices, http.MethodGet, "/api/devices", "", "").Body.Bytes(), &list)
	if len(list.Devices[0].Alerts) != 0 {
		t.Fatalf("switching alerts off closes them: %+v", list.Devices[0].Alerts)
	}
	poll("not watched any more", "up")
	poll("miss", "")
	poll("and miss", "")
	poll("and miss again", "")

	if rr := call(testSrv.handleDevices, http.MethodPost, "/api/devices", "", fmt.Sprintf(`{"id":%d,"name":"core","address":"10.0.0.2","version":"2c","notify_email":"nope"}`, dev.ID)); rr.Code != http.StatusBadRequest {
		t.Fatalf("a bad address is refused, got %d", rr.Code)
	}
}

func TestAgentWork(t *testing.T) {
	for _, c := range []struct {
		monitors, devices int
		want              string
	}{{1, 0, "1 monitor"}, {0, 2, "2 network devices"}, {3, 1, "3 monitors and 1 network device"}} {
		if got := agentWork(c.monitors, c.devices); got != c.want {
			t.Errorf("agentWork(%d, %d) = %q, want %q", c.monitors, c.devices, got, c.want)
		}
	}
}

// When a core switch fails, the ones behind it go down too. That is one alert,
// and they get their own only if they are still down once the core is back.
func TestOutageIsOneAlert(t *testing.T) {
	st := installTestStore(t)
	_, cookie := issueTestSession(t, st)
	ctx := context.Background()
	old := outageRecheck
	outageRecheck = 3 * time.Second
	defer func() { outageRecheck = old }()

	var mu sync.Mutex
	var got []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			Title string `json:"title"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		got = append(got, m.Title)
		mu.Unlock()
	}))
	defer hook.Close()
	expect := func(step string, want ...string) {
		t.Helper()
		testSrv.background.Wait()
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(got, want) {
			t.Fatalf("%s: got %q, want %q", step, got, want)
		}
		got = nil
	}
	call := func(handler http.HandlerFunc, method, path, secret, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if secret != "" {
			req.Header.Set("Authorization", "Bearer "+secret)
		} else {
			req.AddCookie(cookie)
		}
		rr := httptest.NewRecorder()
		handler(rr, req)
		if rr.Code >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, rr.Code, rr.Body.String())
		}
		return rr
	}
	call(testSrv.handleChannels, http.MethodPost, "/api/workspace/channels", "", fmt.Sprintf(`{"kind":"webhook","name":"Ops","url":%q,"events":["devices"]}`, hook.URL))
	var created agentCreateResponse
	_ = json.Unmarshal(call(testSrv.handleAgents, http.MethodPost, "/api/agents", "", `{"name":"office"}`).Body.Bytes(), &created)
	var enrolled struct {
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(call(testSrv.handleAgentEnroll, http.MethodPost, "/api/agent/enroll", "-", fmt.Sprintf(`{"token":%q}`, created.EnrollToken)).Body.Bytes(), &enrolled)

	// gate is next to the agent; core hangs off it, with a and b behind core.
	ids := map[string]int64{}
	for i, name := range []string{"gate", "core", "a", "b"} {
		var d struct {
			ID int64 `json:"id"`
		}
		_ = json.Unmarshal(call(testSrv.handleDevices, http.MethodPost, "/api/devices", "", fmt.Sprintf(`{"name":%q,"address":"10.0.0.%d","version":"2c","community":"public","agent_id":%d}`, name, i+1, created.Agent.ID)).Body.Bytes(), &d)
		ids[name] = d.ID
	}
	near := map[string][]string{"gate": {"core"}, "core": {"gate", "a", "b"}, "a": {"core"}, "b": {"core"}}
	// Recent, because waiting for a neighbor is measured on the clock.
	at := time.Now().UTC().Truncate(time.Second).Add(-3 * time.Minute)
	poll := func(name string, up bool) {
		t.Helper()
		body := `"reachable":false,"error":"no answer"`
		if up {
			var ifs, list []string
			for i, n := range near[name] {
				ifs = append(ifs, fmt.Sprintf(`{"index":%d,"name":%q,"admin":"up","oper":"up"}`, i+1, "to-"+n))
				list = append(list, fmt.Sprintf(`{"local_if":%q,"protocol":"lldp","chassis_id":%q,"port_id":%q}`, "to-"+n, "mac-"+n, "to-"+name))
			}
			body = fmt.Sprintf(`"reachable":true,"interfaces":[%s],"neighbors":{"chassis_id":%q,"list":[%s]}`, strings.Join(ifs, ","), "mac-"+name, strings.Join(list, ","))
		}
		rr := call(testSrv.handleAgentDevices, http.MethodPost, "/api/agent/devices", enrolled.Secret, fmt.Sprintf(`{"samples":[{"device_id":%d,"at":%q,%s}]}`, ids[name], at.Format(time.RFC3339), body))
		if !strings.Contains(rr.Body.String(), `"accepted": 1`) {
			t.Fatalf("poll %s: %s", name, rr.Body.String())
		}
	}
	round := func(down ...string) {
		t.Helper()
		at = at.Add(time.Minute)
		// a is polled first, so its failure is seen before the core's.
		for _, name := range []string{"gate", "a", "core", "b"} {
			poll(name, !slices.Contains(down, name))
		}
	}
	round()
	expect("all up")
	round("core", "a", "b")
	expect("first miss")
	at = at.Add(time.Minute)
	poll("gate", true)
	poll("a", false)
	expect("a is down, but so may be the core in front of it")
	poll("core", false)
	expect("the core explains it", "core is unreachable, with 1 device behind it")
	poll("b", false)
	expect("b went the same way, which is not news")

	var list struct {
		Devices []struct {
			Name   string                    `json:"name"`
			Alerts []store.DeviceAlertFiring `json:"alerts"`
		} `json:"devices"`
	}
	_ = json.Unmarshal(call(testSrv.handleDevices, http.MethodGet, "/api/devices", "", "").Body.Bytes(), &list)
	for _, d := range list.Devices {
		if (d.Name == "a" || d.Name == "b") && (len(d.Alerts) != 1 || d.Alerts[0].Behind != "core") {
			t.Fatalf("%s should say it is behind the core: %+v", d.Name, d.Alerts)
		}
	}

	at = at.Add(30 * time.Second)
	poll("core", true)
	expect("the core is back", "core is reachable again")
	poll("a", true)
	expect("a comes back with it, quietly")
	testSrv.watchOutages(ctx)
	expect("b gets time to answer")
	time.Sleep(outageRecheck + time.Second)
	testSrv.watchOutages(ctx)
	expect("b didn't, so it has its own problem", "b is unreachable")
	testSrv.watchOutages(ctx)
	expect("told once")
	at = at.Add(20 * time.Second)
	poll("b", true)
	expect("b is back", "b is reachable again")
}
