package probe

import (
	"context"
	"time"
)

// RecheckDelays are the waits before a failed check is tried again. A monitor
// only goes down when every try fails, so a dropped connection or a restart
// that takes a few seconds doesn't wake anyone.
var RecheckDelays = []time.Duration{5 * time.Second, 10 * time.Second}

// Confirm runs check, and again after each delay for as long as it fails. It
// returns how many times it ran. wait pauses for a delay and reports false
// when there is no point in going on, such as at shutdown.
func Confirm(delays []time.Duration, check func() bool, wait func(time.Duration) bool) int {
	tries := 1
	for ok := check(); !ok && tries <= len(delays); tries++ {
		if !wait(delays[tries-1]) {
			return tries
		}
		ok = check()
	}
	return tries
}

// Sleep waits for d, or returns false when ctx ends first.
func Sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
