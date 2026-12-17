package topology

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"qnetward/internal/store"
)

// network builds devices from cables like "1-2", each polled a moment ago.
func network(now time.Time, count int64, cables ...string) []store.NetworkDevice {
	out := make([]store.NetworkDevice, count)
	for i := range out {
		id := int64(i + 1)
		at := now.Add(-10 * time.Second)
		out[i] = device(id, 7, fmt.Sprintf("d%d", id), fmt.Sprintf("10.0.0.%d", id), fmt.Sprintf("mac%d", id), nil)
		out[i].IntervalSeconds, out[i].AlertUnreachable, out[i].LastPolledAt = 60, true, &at
	}
	for _, c := range cables {
		var a, b int64
		_, _ = fmt.Sscanf(c, "%d-%d", &a, &b)
		out[a-1].Neighbors = append(out[a-1].Neighbors, store.DeviceNeighbor{LocalIf: c, ChassisID: fmt.Sprintf("mac%d", b)})
	}
	return out
}

// describe writes outages as "2*>3,4": the root (* when it is new) and what
// is behind it.
func describe(list []Outage) string {
	var parts []string
	for _, o := range list {
		s := fmt.Sprint(o.Root.ID)
		if o.RootNew {
			s += "*"
		}
		var behind []string
		for _, d := range o.Behind {
			behind = append(behind, fmt.Sprint(d.ID))
		}
		sort.Strings(behind)
		if len(behind) > 0 {
			s += ">" + strings.Join(behind, ",")
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

func TestOutages(t *testing.T) {
	now := time.Now()
	// 1 is next to the agent; 2 is the core, with 3 and 4 behind it, and 5
	// behind 4.
	tree := []string{"1-2", "2-3", "2-4", "4-5"}
	type setup func(d []store.NetworkDevice, st map[int64]store.OutageState)
	down := func(ids ...int64) setup {
		return func(d []store.NetworkDevice, st map[int64]store.OutageState) {
			for _, id := range ids {
				d[id-1].Status = "down"
				st[id] = store.OutageState{Since: now.Add(-5 * time.Second)}
			}
		}
	}
	for _, c := range []struct {
		name   string
		count  int64
		cables []string
		setup  []setup
		want   string
	}{
		{"one device", 5, tree, []setup{down(3)}, "3*"},
		{"a core takes what is behind it", 5, tree, []setup{down(2, 3, 4, 5)}, "2*>3,4,5"},
		{"two separate failures", 5, tree, []setup{down(3, 5)}, "3* 5*"},
		{"everything, so the busiest is named", 5, tree, []setup{down(1, 2, 3, 4, 5)}, "2*>1,3,4,5"},
		{"two failures side by side each have a way in", 3, []string{"1-2", "1-3", "2-3"}, []setup{down(2, 3)}, "2* 3*"},
		{"no cables known", 3, nil, []setup{down(1, 2)}, "1* 2*"},
		{"late ones join a failure already told", 5, tree, []setup{down(2, 3, 4, 5), func(_ []store.NetworkDevice, st map[int64]store.OutageState) {
			st[2] = store.OutageState{Since: now.Add(-time.Minute), Reported: true}
			st[3] = store.OutageState{Since: now.Add(-time.Minute), Reported: true}
		}}, "2>4,5"},
		{"all told", 5, tree, []setup{down(3), func(_ []store.NetworkDevice, st map[int64]store.OutageState) {
			st[3] = store.OutageState{Since: now, Reported: true}
		}}, ""},
		{"waits for a neighbor that missed once", 5, tree, []setup{down(3), func(d []store.NetworkDevice, _ map[int64]store.OutageState) {
			d[1].Status = "down"
		}}, ""},
		{"not for one that can only be behind", 5, tree, []setup{down(2, 3), func(d []store.NetworkDevice, _ map[int64]store.OutageState) {
			d[3].Status, d[4].Status = "down", "down"
		}}, "2*>3"},
		{"but not for one whose alert is off", 5, tree, []setup{down(3), func(d []store.NetworkDevice, _ map[int64]store.OutageState) {
			d[1].Status, d[1].AlertUnreachable = "down", false
		}}, "2>3"},
		{"waits for a neighbor last polled before the failure", 5, tree, []setup{down(3), func(d []store.NetworkDevice, _ map[int64]store.OutageState) {
			old := now.Add(-10 * time.Minute)
			d[1].LastPolledAt = &old
		}}, ""},
		{"but not forever", 5, tree, []setup{down(3), func(d []store.NetworkDevice, st map[int64]store.OutageState) {
			old := now.Add(-time.Hour)
			d[1].LastPolledAt = &old
			st[3] = store.OutageState{Since: now.Add(-4 * time.Minute)}
		}}, "3*"},
		{"a paused neighbor says nothing", 2, []string{"1-2"}, []setup{down(2), func(d []store.NetworkDevice, _ map[int64]store.OutageState) {
			d[0].Enabled = false
		}}, "2*"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, st := network(now, c.count, c.cables...), map[int64]store.OutageState{}
			for _, s := range c.setup {
				s(d, st)
			}
			if got := describe(Outages(d, st, now)); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

// A small switch nobody monitors still joins what is plugged into it.
func TestOutagesThroughUnmonitoredSwitch(t *testing.T) {
	now := time.Now()
	d := network(now, 3, "1-2")
	for _, i := range []int{1, 2} {
		d[i].Neighbors = append(d[i].Neighbors, store.DeviceNeighbor{LocalIf: "9", ChassisID: "dumb-switch"})
	}
	st := map[int64]store.OutageState{}
	for _, i := range []int{1, 2} {
		d[i].Status = "down"
		st[d[i].ID] = store.OutageState{Since: now}
	}
	if got := describe(Outages(d, st, now)); got != "2*>3" {
		t.Fatalf("got %q", got)
	}
}
