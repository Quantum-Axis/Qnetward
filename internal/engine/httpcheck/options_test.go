package httpcheck

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestResponseChecks(t *testing.T) {
	body := `{"status":"ok","count":3,"ready":true,"note":null,"items":[{"name":"a"},{"name":"b"}],"tags":["x","y"],"odd.key":1}`
	json := func(path, op, value string) Check { return Check{Kind: "json", Path: path, Op: op, Value: value} }
	cases := []struct {
		check Check
		want  string // "" passes
	}{
		{Check{Kind: "contains", Value: `"status"`}, ""},
		{Check{Kind: "contains", Value: "Welcome"}, `the response doesn't contain "Welcome"`},
		{Check{Kind: "not_contains", Value: "error"}, ""},
		{Check{Kind: "not_contains", Value: "ready"}, `the response contains "ready"`},
		{json("status", "equals", "ok"), ""},
		{json("status", "equals", "up"), `status is "ok", expected "up"`},
		{json("status", "not_equals", "down"), ""},
		{json("$.items[1].name", "equals", "b"), ""},
		{json("items[2].name", "exists", ""), "items[2].name isn't in the response"},
		{json(`["odd.key"]`, "equals", "1.0"), ""},
		{json("count", "greater", "2"), ""},
		{json("count", "less", "3"), "count is 3, expected less than 3"},
		{json("status", "greater", "1"), `status is "ok", not a number`},
		{json("ready", "equals", "true"), ""},
		{json("note", "equals", "null"), ""},
		{json("note", "exists", ""), ""},
		{json("tags", "contains", "y"), ""},
		{json("tags", "contains", "z"), `tags doesn't contain "z"`},
	}
	for _, c := range cases {
		if err := c.check.normalize(); err != nil {
			t.Errorf("%+v: %v", c.check, err)
			continue
		}
		got := ""
		if err := verify([]Check{c.check}, []byte(body), false); err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%+v: got %q, want %q", c.check, got, c.want)
		}
	}
	if err := verify([]Check{json("a", "exists", "")}, []byte("<html>"), false); err == nil || err.Error() != "the response isn't valid JSON" {
		t.Errorf("HTML as JSON: %v", err)
	}
}

func TestNormalizeOptions(t *testing.T) {
	ok := Options{Method: " post ", Headers: []Header{{Name: "x-api-key", Value: " k "}}, Body: "{}"}
	if err := ok.Normalize(); err != nil || ok.Method != "POST" || ok.Headers[0] != (Header{"X-Api-Key", "k"}) {
		t.Errorf("got %+v, %v", ok, err)
	}
	for name, bad := range map[string]Options{
		"method":        {Method: "BREW"},
		"body on GET":   {Body: "x"},
		"header name":   {Headers: []Header{{Name: "a b"}}},
		"header value":  {Headers: []Header{{Name: "A", Value: "x\r\nB: y"}}},
		"host header":   {Headers: []Header{{Name: "host", Value: "x"}}},
		"twice":         {Headers: []Header{{Name: "A"}, {Name: "a"}}},
		"big body":      {Method: "POST", Body: strings.Repeat("x", MaxRequestBody+1)},
		"HEAD checks":   {Method: "HEAD", Checks: []Check{{Kind: "contains", Value: "x"}}},
		"empty text":    {Checks: []Check{{Kind: "contains"}}},
		"bad path":      {Checks: []Check{{Kind: "json", Path: "a..b", Op: "exists"}}},
		"unclosed path": {Checks: []Check{{Kind: "json", Path: "a[1", Op: "exists"}}},
		"bad op":        {Checks: []Check{{Kind: "json", Path: "a", Op: "like"}}},
		"not a number":  {Checks: []Check{{Kind: "json", Path: "a", Op: "less", Value: "x"}}},
	} {
		if err := bad.Normalize(); err == nil {
			t.Errorf("%s should be refused", name)
		}
	}
}

func TestRunSendsTheRequestAndTimesIt(t *testing.T) {
	var other *httptest.Server
	seen := make(chan string, 4)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, other.URL, http.StatusFound)
			return
		case "/away-with-body":
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
			return
		case "/slow":
			time.Sleep(400 * time.Millisecond)
		}
		body, _ := io.ReadAll(r.Body)
		seen <- fmt.Sprintf("%s %s %s %s", r.Method, r.Header.Get("X-Api-Key"), r.Header.Get("Content-Type"), body)
		time.Sleep(60 * time.Millisecond)
		_, _ = io.WriteString(w, `{"status":"degraded"}`)
	}))
	defer site.Close()
	other = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- "other " + r.Header.Get("X-Api-Key")
	}))
	defer other.Close()

	opts := &Options{Method: "POST", Headers: []Header{{Name: "X-Api-Key", Value: "secret"}}, Body: `{"q":1}`,
		Checks: []Check{{Kind: "json", Path: "status", Op: "equals", Value: "ok"}}}
	res, err := Run(context.Background(), site.URL, Config{Options: opts})
	if err != nil {
		t.Fatal(err)
	}
	if got := <-seen; got != `POST secret application/json {"q":1}` {
		t.Errorf("the server saw %q", got)
	}
	if res.Problem == nil || res.Problem.Error() != `status is "degraded", expected "ok"` {
		t.Errorf("problem = %v", res.Problem)
	}
	sum := res.Timing.DNS + res.Timing.Connect + res.Timing.TLS + res.Timing.Wait + res.Timing.Download
	total := float64(res.Duration) / float64(time.Millisecond)
	if res.Timing.Wait < 55 || sum > total+1 || sum < total*0.7 {
		t.Errorf("timing %+v doesn't add up to %.1f ms", res.Timing, total)
	}

	// A header meant for one site doesn't follow a redirect to another, and
	// neither does a body.
	if _, err := Run(context.Background(), site.URL+"/away", Config{Options: opts}); err != nil {
		t.Fatal(err)
	}
	if got := <-seen; got != "other " {
		t.Errorf("the other site saw %q", got)
	}
	if _, err := Run(context.Background(), site.URL+"/away-with-body", Config{Options: opts}); err == nil || !strings.Contains(err.Error(), "wasn't sent the request body") {
		t.Errorf("body redirect: %v", err)
	}

	_, err = Run(context.Background(), site.URL+"/slow", Config{Timeout: 150 * time.Millisecond})
	if err == nil || err.Error() != "timed out after 0.15 seconds waiting for the server to answer" {
		t.Errorf("slow server: %v", err)
	}
}

func TestOptionsHideValues(t *testing.T) {
	o := &Options{Headers: []Header{{Name: "Authorization", Value: "Bearer x"}}}
	raw, _ := json.Marshal(o.WithoutValues())
	if strings.Contains(string(raw), "Bearer") || o.Headers[0].Value == "" {
		t.Errorf("got %s from %+v", raw, o)
	}
}
