package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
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
