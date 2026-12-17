package store

import (
	"context"
	"testing"
	"time"

	"qnetward/internal/engine/httpcheck"
)

func TestHeartbeatIsClaimedWhenOverdue(t *testing.T) {
	st := openTestStore(t, Config{BatchSize: 1, FlushInterval: 5 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	owner, err := st.CreateUser(ctx, "Heartbeat Owner", testEmail("heartbeat-owner"), "hash", false)
	if err != nil {
		t.Fatal(err)
	}
	ws := mustOwnedWorkspaceID(t, st, owner.ID)
	m, err := st.SaveMonitor(ctx, Monitor{WorkspaceID: ws, UserID: owner.ID, Name: "Backup", Protocol: "heartbeat", IntervalSeconds: 3600, GraceSeconds: 60,
		HeartbeatToken: testEmail("token"), Enabled: true}, 0)
	if err != nil {
		t.Fatal(err)
	}
	claimed := func(step string) bool {
		t.Helper()
		if _, err := st.db.ExecContext(ctx, `UPDATE monitors SET next_run_at = NOW() - INTERVAL '10 years' WHERE id = $1`, m.ID); err != nil {
			t.Fatal(err)
		}
		due, err := st.ClaimDueMonitors(ctx, 1)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		return len(due) == 1 && due[0].ID == m.ID
	}
	if claimed("before the first call") {
		t.Fatal("a job that never called isn't late")
	}
	if _, err := st.RecordMonitorCheck(ctx, m, MonitorCheck{CheckedAt: time.Now(), OK: true, Ping: true}); err != nil {
		t.Fatal(err)
	}
	if !claimed("after it") {
		t.Fatal("an overdue heartbeat should be claimed")
	}

	// An agent too old to send custom requests isn't given one.
	var agent int64
	if err := st.db.QueryRowContext(ctx, `INSERT INTO probe_agents (workspace_id, name, version) VALUES ($1, 'edge', '0.6.0') RETURNING id`, ws).Scan(&agent); err != nil {
		t.Fatal(err)
	}
	custom := Monitor{WorkspaceID: ws, Protocol: "http", Target: "https://example.com/", IntervalSeconds: 60, LocationIDs: []int64{agent},
		HTTP: &httpcheck.Options{Method: "POST"}}
	if _, err := st.SaveMonitor(ctx, custom, 0); err == nil {
		t.Fatal("agent 0.6.0 can't run custom requests")
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE probe_agents SET version = '0.7.0' WHERE id = $1`, agent); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveMonitor(ctx, custom, 0); err != nil {
		t.Fatal(err)
	}
}

func TestVersionAtLeast(t *testing.T) {
	for v, want := range map[string]bool{"0.7.0": true, "0.6.9": false, "0.10.0": true, "v1.0.0": true, "": false, "dev": false} {
		if VersionAtLeast(v, "0.7.0") != want {
			t.Errorf("%q: want %v", v, want)
		}
	}
}
