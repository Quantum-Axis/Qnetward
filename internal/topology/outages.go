package topology

import (
	"sort"
	"time"

	"qnetward/internal/store"
)

// outageWait is the longest an alert waits for its neighbors to be polled, to
// learn whether the device itself failed or one in front of it did.
const outageWait = 3 * time.Minute

// Outage is one failure: the device that failed, and the ones nobody has been
// told about yet that are only unreachable because of it.
type Outage struct {
	Root store.NetworkDevice
	// RootNew is set when the root itself still has to be reported. It can be
	// false because it already was, or because its alert is switched off.
	RootNew bool
	Behind  []store.NetworkDevice
}

// Outages groups unreachable devices by the failure that caused them.
//
// We don't know where in the network an agent sits, but we don't need to: a
// failed device that touches one still answering is where the trouble starts,
// and failed devices that only touch other failed ones are behind it. With
// nothing left answering, the device that joins the most others is named.
//
// A group is left out, to be looked at again shortly, while a neighbor could
// still change the answer.
func Outages(devices []store.NetworkDevice, states map[int64]store.OutageState, now time.Time) []Outage {
	byID := map[int64]store.NetworkDevice{}
	failed := map[int64]bool{}
	for _, d := range devices {
		byID[d.ID] = d
		failed[d.ID] = d.Enabled && d.Status == "down"
	}
	next := adjacency(Build(devices))

	var out []Outage
	seen := map[int64]bool{}
	for _, d := range devices { // in a stable order
		if !failed[d.ID] || seen[d.ID] {
			continue
		}
		group := []int64{d.ID}
		seen[d.ID] = true
		for i := 0; i < len(group); i++ {
			for _, n := range next[group[i]] {
				if failed[n] && !seen[n] {
					seen[n] = true
					group = append(group, n)
				}
			}
		}

		// When the first unreported device in the group started failing, and
		// when its failure was confirmed.
		var started, confirmed time.Time
		for _, id := range group {
			st, ok := states[id]
			if !ok || st.Reported {
				continue
			}
			first := st.Since.Add(-time.Duration(byID[id].IntervalSeconds) * time.Second)
			if started.IsZero() || first.Before(started) {
				started = first
			}
			if confirmed.IsZero() || st.Since.Before(confirmed) {
				confirmed = st.Since
			}
		}
		if started.IsZero() {
			continue // everyone already knows
		}

		unsure, suspects, suspectEdge := false, false, false
		var edge []int64
		for _, id := range group {
			// Missed one poll so far: the next one says if it's really down.
			_, known := states[id]
			suspect := !known && byID[id].AlertUnreachable
			suspects = suspects || suspect
			touches := false
			for _, n := range next[id] {
				if failed[n] || !byID[n].Enabled || byID[n].Status != "up" {
					continue
				}
				touches = true
				// It answered before the failure began, which proves nothing.
				if at := byID[n].LastPolledAt; at == nil || at.Before(started) {
					unsure = true
				}
			}
			if touches {
				edge = append(edge, id)
				suspectEdge = suspectEdge || suspect
			}
		}
		// A suspect only matters if it could be the cause. One that can only be
		// behind another failure doesn't hold up its alert.
		if suspectEdge || (suspects && len(edge) == 0) {
			unsure = true
		}
		if unsure && now.Sub(confirmed) < outageWait {
			continue
		}
		if len(edge) == 0 {
			edge = []int64{busiest(group, next, states)}
		}
		out = append(out, split(group, edge, next, byID, states)...)
	}
	return out
}

// split gives every device in a group to the nearest failure.
func split(group, edge []int64, next map[int64][]int64, byID map[int64]store.NetworkDevice, states map[int64]store.OutageState) []Outage {
	in := map[int64]bool{}
	for _, id := range group {
		in[id] = true
	}
	sort.Slice(edge, func(a, b int) bool { return edge[a] < edge[b] })
	root := map[int64]int64{}
	queue := append([]int64(nil), edge...)
	for _, id := range edge {
		root[id] = id
	}
	for i := 0; i < len(queue); i++ {
		for _, n := range next[queue[i]] {
			if _, done := root[n]; in[n] && !done {
				root[n] = root[queue[i]]
				queue = append(queue, n)
			}
		}
	}
	isNew := func(id int64) bool {
		st, ok := states[id]
		return ok && !st.Reported
	}
	var out []Outage
	for _, r := range edge {
		o := Outage{Root: byID[r], RootNew: isNew(r)}
		for _, id := range queue {
			if id != r && root[id] == r && isNew(id) {
				o.Behind = append(o.Behind, byID[id])
			}
		}
		if o.RootNew || len(o.Behind) > 0 {
			out = append(out, o)
		}
	}
	return out
}

// busiest picks the device to name when a whole network stopped answering:
// one people already heard about, then the one that joins the most others.
func busiest(group []int64, next map[int64][]int64, states map[int64]store.OutageState) int64 {
	best := group[0]
	better := func(a, b int64) bool {
		if states[a].Reported != states[b].Reported {
			return states[a].Reported
		}
		if len(next[a]) != len(next[b]) {
			return len(next[a]) > len(next[b])
		}
		return a < b
	}
	for _, id := range group[1:] {
		if better(id, best) {
			best = id
		}
	}
	return best
}

// adjacency lists which monitored devices are next to each other, directly or
// through one machine that isn't monitored, such as a small switch.
func adjacency(g Graph) map[int64][]int64 {
	device := map[string]int64{}
	for _, n := range g.Nodes {
		device[n.ID] = n.DeviceID
	}
	near := map[string][]string{}
	for _, l := range g.Links {
		near[l.A.Node] = append(near[l.A.Node], l.B.Node)
		near[l.B.Node] = append(near[l.B.Node], l.A.Node)
	}
	out := map[int64][]int64{}
	for _, n := range g.Nodes {
		if n.DeviceID == 0 {
			continue
		}
		found := map[int64]bool{}
		add := func(id int64) {
			if id != 0 && id != n.DeviceID && !found[id] {
				found[id] = true
				out[n.DeviceID] = append(out[n.DeviceID], id)
			}
		}
		for _, m := range near[n.ID] {
			add(device[m])
			if device[m] == 0 {
				for _, far := range near[m] {
					add(device[far])
				}
			}
		}
		sort.Slice(out[n.DeviceID], func(a, b int) bool { return out[n.DeviceID][a] < out[n.DeviceID][b] })
	}
	return out
}
