// Package topology turns what each network device says about its neighbors
// into one map: a node per machine and a link per cable.
package topology

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"qnetward/internal/store"
)

// Node is a device the workspace monitors, or a machine one of them hears.
type Node struct {
	ID       string `json:"id"`
	DeviceID int64  `json:"device_id,omitempty"` // 0 when it isn't monitored
	Name     string `json:"name"`
	Address  string `json:"address,omitempty"`
	Descr    string `json:"descr,omitempty"`
	Kind     string `json:"kind"`   // router, switch, firewall, ap, phone, host, or unknown
	Status   string `json:"status"` // up, down, unknown, or discovered
}

// End is one side of a link. The numbers come from a monitored device's
// interface; the other side may have none.
type End struct {
	Node      string `json:"node"`
	Interface string `json:"interface,omitempty"`
	known     bool   // Interface is one of a monitored device's own
}

// Link is a cable between two nodes.
type Link struct {
	ID       string    `json:"id"`
	A        End       `json:"a"`
	B        End       `json:"b"`
	Status   string    `json:"status"` // up, down, or unknown
	Protocol string    `json:"protocol"`
	SpeedBps uint64    `json:"speed_bps"`
	ABps     float64   `json:"a_to_b_bps"`
	BBps     float64   `json:"b_to_a_bps"`
	ErrorsPS float64   `json:"errors_ps"`
	HasRates bool      `json:"has_rates"`
	SeenAt   time.Time `json:"seen_at"`
	bothEnds bool      // both devices described it
}

// Graph is the whole map.
type Graph struct {
	Nodes []Node `json:"nodes"`
	Links []Link `json:"links"`
	// Unread counts devices whose neighbors haven't been read yet.
	Unread int `json:"unread"`
}

type managed struct {
	dev   store.NetworkDevice
	id    string
	agent int64
	name  string // the device's own name for itself, normalized
	ifs   []store.DeviceIf
}

// iface finds one of the device's interfaces by any name a neighbor may use
// for it: "Gi1/0/1" or "GigabitEthernet1/0/1".
func (m *managed) iface(names ...string) *store.DeviceIf {
	for _, n := range names {
		if n == "" {
			continue
		}
		for i := range m.ifs {
			if strings.EqualFold(m.ifs[i].Name, n) || strings.EqualFold(m.ifs[i].Descr, n) {
				return &m.ifs[i]
			}
		}
	}
	return nil
}

// Build draws the map from every device in a workspace.
func Build(devices []store.NetworkDevice) Graph {
	g := Graph{Nodes: []Node{}, Links: []Link{}}
	all := make([]*managed, 0, len(devices))
	byID := map[string]*managed{}
	for _, d := range devices {
		m := &managed{dev: d, id: fmt.Sprintf("device-%d", d.ID)}
		if d.AgentID != nil {
			m.agent = *d.AgentID
		}
		var sys store.DeviceSys
		_ = json.Unmarshal(d.Sys, &sys)
		_ = json.Unmarshal(d.Interfaces, &m.ifs)
		m.name = hostname(sys.Name)
		all = append(all, m)
		byID[m.id] = m
		if !d.NeighborsRead {
			g.Unread++
		}
	}

	caps := map[string][]string{} // what neighbors say a node can do
	found := map[string]*Node{}   // machines heard but not monitored
	var links []*Link
	for _, m := range all {
		for i, n := range m.dev.Neighbors {
			local := End{Node: m.id, Interface: n.LocalIf, known: m.iface(n.LocalIf) != nil}
			var remote End
			if peer := match(all, m, n); peer != nil {
				if peer == m {
					continue // a loop back into the same device
				}
				remote = End{Node: peer.id, Interface: firstOf(n.PortID, n.PortDescr)}
				if f := peer.iface(n.PortID, n.PortDescr); f != nil {
					remote.Interface, remote.known = f.Name, true
				}
			} else {
				id := foundID(m, n, i)
				if found[id] == nil {
					found[id] = &Node{ID: id, Name: firstOf(n.Name, n.Address, n.ChassisID, "Unnamed device"), Address: n.Address, Descr: n.Descr, Status: "discovered"}
				}
				remote = End{Node: id, Interface: firstOf(n.PortDescr, n.PortID)}
			}
			caps[remote.Node] = append(caps[remote.Node], n.Capabilities...)
			links = addLink(links, local, remote, n)
		}
	}

	for _, m := range all {
		status := m.dev.Status
		if !m.dev.Enabled {
			status = "unknown"
		}
		var sys store.DeviceSys
		_ = json.Unmarshal(m.dev.Sys, &sys)
		g.Nodes = append(g.Nodes, Node{ID: m.id, DeviceID: m.dev.ID, Name: m.dev.Name, Address: m.dev.Address, Descr: sys.Descr, Kind: kindOf(caps[m.id], sys.Descr), Status: status})
	}
	ids := make([]string, 0, len(found))
	for id := range found {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		n := *found[id]
		n.Kind = kindOf(caps[id], n.Descr)
		g.Nodes = append(g.Nodes, n)
	}
	for i, l := range links {
		l.ID = fmt.Sprintf("link-%d", i+1)
		measure(l, byID)
		g.Links = append(g.Links, *l)
	}
	return g
}

// addLink adds a cable, or completes it when its other end already told us
// about it. Two cables between the same devices stay two links, and when a
// port name can't be matched, the ends that do match decide.
func addLink(links []*Link, local, remote End, n store.DeviceNeighbor) []*Link {
	// fit scores two descriptions of one end: 1 when they agree, 0 when one
	// of them can't say, -1 when they differ.
	fit := func(x, y End) int {
		switch {
		case !x.known || !y.known:
			return 0
		case x.Interface == y.Interface:
			return 1
		}
		return -1
	}
	var best *Link
	score := -1
	for _, l := range links {
		// Only a link described from the far end alone can be this one.
		if l.bothEnds || l.A.Node != remote.Node || l.B.Node != local.Node {
			continue
		}
		x, y := fit(l.A, remote), fit(l.B, local)
		if x >= 0 && y >= 0 && x+y > score {
			best, score = l, x+y
		}
	}
	if best == nil {
		return append(links, &Link{A: local, B: remote, Protocol: n.Protocol, SeenAt: n.SeenAt})
	}
	best.B, best.bothEnds = local, true
	if n.SeenAt.After(best.SeenAt) {
		best.SeenAt = n.SeenAt
	}
	return links
}

// measure fills in a link's state and traffic from its monitored ends.
func measure(l *Link, byID map[string]*managed) {
	l.Status = "unknown"
	for _, side := range []struct {
		end End
		isA bool
	}{{l.A, true}, {l.B, false}} {
		m := byID[side.end.Node]
		if m == nil {
			continue
		}
		f := m.iface(side.end.Interface)
		// An unreachable device's last numbers are stale.
		if f == nil || m.dev.Status != "up" {
			continue
		}
		if f.Admin != "up" || f.Oper != "up" {
			l.Status = "down"
		} else if l.Status == "unknown" {
			l.Status = "up"
		}
		if l.SpeedBps == 0 || (f.SpeedBps > 0 && f.SpeedBps < l.SpeedBps) {
			l.SpeedBps = f.SpeedBps
		}
		if errs := f.InErrorsPS + f.OutErrorsPS; errs > l.ErrorsPS {
			l.ErrorsPS = errs
		}
		if f.HasRates && !l.HasRates {
			l.HasRates = true
			l.ABps, l.BBps = f.OutBps, f.InBps
			if !side.isA {
				l.ABps, l.BBps = f.InBps, f.OutBps
			}
		}
	}
}

// match finds the monitored device a neighbor entry is about. Its LLDP
// identity is unique everywhere. Addresses and names are only trusted among
// devices polled by the same agent, since two sites can both have a 10.0.0.1,
// and never when more than one device fits.
func match(all []*managed, from *managed, n store.DeviceNeighbor) *managed {
	only := func(fits func(*managed) bool) *managed {
		var hit *managed
		for _, m := range all {
			if fits(m) {
				if hit != nil {
					return nil
				}
				hit = m
			}
		}
		return hit
	}
	if n.ChassisID != "" {
		if m := only(func(m *managed) bool { return strings.EqualFold(m.dev.ChassisID, n.ChassisID) }); m != nil {
			return m
		}
	}
	if n.Address != "" {
		if m := only(func(m *managed) bool { return m.agent == from.agent && m.dev.Address == n.Address }); m != nil {
			return m
		}
	}
	if name := hostname(n.Name); name != "" {
		return only(func(m *managed) bool {
			// Different identities mean different machines with the same name.
			if n.ChassisID != "" && m.dev.ChassisID != "" {
				return false
			}
			return m.agent == from.agent && m.name == name
		})
	}
	return nil
}

// foundID names an unmonitored machine so that every device that hears it
// points at the same node.
func foundID(from *managed, n store.DeviceNeighbor, i int) string {
	switch {
	case n.ChassisID != "":
		return "found-" + strings.ToLower(n.ChassisID)
	case hostname(n.Name) != "":
		return fmt.Sprintf("found-%d-%s", from.agent, hostname(n.Name))
	case n.Address != "":
		return fmt.Sprintf("found-%d-%s", from.agent, n.Address)
	}
	return fmt.Sprintf("found-%s-%d", from.id, i)
}

// hostname is a name without its domain, so "core-1.example.com" and "core-1"
// compare equal.
func hostname(s string) string {
	s, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(s)), ".")
	return s
}

func firstOf(list ...string) string {
	for _, s := range list {
		if s != "" {
			return s
		}
	}
	return ""
}

// kindOf guesses what a machine is from what it says it can do, then from its
// description. Phones and access points also bridge, so they come first.
func kindOf(caps []string, descr string) string {
	has := map[string]bool{}
	for _, c := range caps {
		has[c] = true
	}
	d := strings.ToLower(descr)
	switch {
	case has["phone"]:
		return "phone"
	case has["ap"], strings.Contains(d, "access point"):
		return "ap"
	case strings.Contains(d, "firewall"), strings.Contains(d, "fortigate"), strings.Contains(d, "pfsense"):
		return "firewall"
	case has["bridge"], strings.Contains(d, "switch"):
		return "switch"
	case has["router"], strings.Contains(d, "router"):
		return "router"
	case has["station"]:
		return "host"
	}
	return "unknown"
}
