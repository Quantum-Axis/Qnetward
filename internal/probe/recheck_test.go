package probe

import (
	"testing"
	"time"
)

func TestConfirm(t *testing.T) {
	delays := []time.Duration{1, 2}
	for _, c := range []struct {
		name    string
		results []bool
		stopAt  int // wait refuses on this call; 0 never
		tries   int
	}{
		{"passes at once", []bool{true}, 0, 1},
		{"a blip passes on the second try", []bool{false, true}, 0, 2},
		{"passes on the last try", []bool{false, false, true}, 0, 3},
		{"really down", []bool{false, false, false}, 0, 3},
		{"stops at shutdown", []bool{false}, 1, 1},
	} {
		ran, waits := 0, 0
		got := Confirm(delays, func() bool { ran++; return c.results[ran-1] }, func(time.Duration) bool { waits++; return waits != c.stopAt })
		if got != c.tries || ran != c.tries {
			t.Errorf("%s: %d tries, ran %d, want %d", c.name, got, ran, c.tries)
		}
	}
}
