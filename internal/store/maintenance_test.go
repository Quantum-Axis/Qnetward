package store

import (
	"testing"
	"time"
)

func TestMaintenanceOccurrence(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse("2006-01-02 15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct {
		name, repeats, start, end, now string
		active                         bool
		next                           string // empty when there is none
	}{
		{"before", "none", "2026-12-01 10:00", "2026-12-01 11:00", "2026-12-01 09:59", false, "2026-12-01 10:00"},
		{"starts on the minute", "none", "2026-12-01 10:00", "2026-12-01 11:00", "2026-12-01 10:00", true, "2026-12-01 10:00"},
		{"over on the minute", "none", "2026-12-01 10:00", "2026-12-01 11:00", "2026-12-01 11:00", false, ""},
		{"daily, across midnight", "daily", "2026-12-01 23:30", "2026-12-02 00:30", "2026-12-09 00:10", true, "2026-12-08 23:30"},
		{"daily, between", "daily", "2026-12-01 10:00", "2026-12-01 11:00", "2026-12-09 12:00", false, "2026-12-10 10:00"},
		{"daily, not started yet", "daily", "2026-12-01 10:00", "2026-12-01 11:00", "2026-11-20 10:30", false, "2026-12-01 10:00"},
		{"weekly", "weekly", "2026-12-01 10:00", "2026-12-01 11:00", "2026-12-15 10:30", true, "2026-12-15 10:00"},
		{"weekly, other day", "weekly", "2026-12-01 10:00", "2026-12-01 11:00", "2026-12-16 10:30", false, "2026-12-22 10:00"},
	} {
		w := MaintenanceWindow{StartsAt: at(c.start), EndsAt: at(c.end), Repeats: c.repeats}
		w.fill(at(c.now))
		got := ""
		if w.NextStart != nil {
			got = w.NextStart.Format("2006-01-02 15:04")
		}
		if w.Active != c.active || got != c.next {
			t.Errorf("%s: active %v next %q, want %v %q", c.name, w.Active, got, c.active, c.next)
		}
	}
}
