package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"qnetward/internal/engine/httpcheck"
)

func TestAgentSendsCustomRequests(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		if r.Method != "POST" || r.Header.Get("X-Key") != "k" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, "maintenance mode")
	}))
	defer site.Close()
	job := agentJob{MonitorID: 1, Protocol: "http", Target: site.URL, HTTP: &httpcheck.Options{Method: "POST", Headers: []httpcheck.Header{{Name: "X-Key", Value: "k"}}}}
	if res := runAgentJob(context.Background(), job); !res.OK || res.Timing == nil || res.Timing.Wait == 0 {
		t.Fatalf("got %+v", res)
	}
	changed := job
	changed.HTTP = &httpcheck.Options{Method: "POST", Headers: job.HTTP.Headers, Checks: []httpcheck.Check{{Kind: "contains", Value: "Welcome"}}}
	if res := runAgentJob(context.Background(), changed); res.OK || res.Error != `the response doesn't contain "Welcome"` || *res.StatusCode != 200 {
		t.Fatalf("got %+v", res)
	}
	if job.same(changed) || !job.same(job) {
		t.Fatal("new response checks should restart the job")
	}
}
