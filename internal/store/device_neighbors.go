package store

import (
	"slices"
	"time"
)

// lostNeighborKept is how long a neighbor stays known after its link went
// down, so the map shows the broken link instead of quietly dropping it.
const lostNeighborKept = 7 * 24 * time.Hour

// DeviceNeighbor is another machine a device hears on one of its interfaces.
type DeviceNeighbor struct {
	LocalIf      string    `json:"local_if"`
	Protocol     string    `json:"protocol"` // lldp or cdp
	ChassisID    string    `json:"chassis_id,omitempty"`
	PortID       string    `json:"port_id,omitempty"`
	PortDescr    string    `json:"port_descr,omitempty"`
	Name         string    `json:"name,omitempty"`
	Descr        string    `json:"descr,omitempty"`
	Address      string    `json:"address,omitempty"`
	Capabilities []string  `json:"capabilities,omitempty"`
	SeenAt       time.Time `json:"seen_at"`
}

// DeviceNeighbors is one reading of a device's neighbor tables.
type DeviceNeighbors struct {
	ChassisID string           `json:"chassis_id"`
	List      []DeviceNeighbor `json:"list"`
}

var neighborCapabilities = []string{"other", "repeater", "bridge", "ap", "router", "phone", "cable", "station"}

// clean bounds what an agent sent.
func (n *DeviceNeighbors) clean() {
	n.ChassisID = clip(n.ChassisID, 120)
	if len(n.List) > 256 {
		n.List = n.List[:256]
	}
	for i := range n.List {
		d := &n.List[i]
		d.LocalIf, d.ChassisID, d.PortID, d.PortDescr = clip(d.LocalIf, 120), clip(d.ChassisID, 120), clip(d.PortID, 120), clip(d.PortDescr, 120)
		d.Name, d.Descr, d.Address = clip(d.Name, 120), clip(d.Descr, 200), clip(d.Address, 64)
		if d.Protocol != "cdp" {
			d.Protocol = "lldp"
		}
		d.Capabilities = slices.DeleteFunc(d.Capabilities, func(c string) bool { return !slices.Contains(neighborCapabilities, c) })
		if len(d.Capabilities) > len(neighborCapabilities) {
			d.Capabilities = d.Capabilities[:len(neighborCapabilities)]
		}
	}
}

// mergeNeighbors is the device's new neighbor list. A device forgets a
// neighbor about two minutes after the link drops, so ones last heard on an
// interface that is down now are kept for a while.
func mergeNeighbors(prev, now []DeviceNeighbor, ifs []DeviceIf, at time.Time) []DeviceNeighbor {
	out := make([]DeviceNeighbor, 0, len(now))
	heard := map[string]bool{}
	for _, n := range now {
		n.SeenAt = at
		heard[n.LocalIf] = true
		out = append(out, n)
	}
	down := map[string]bool{}
	for _, f := range ifs {
		if f.Admin == "up" && f.Oper != "up" {
			down[f.Name] = true
		}
	}
	for _, n := range prev {
		if !heard[n.LocalIf] && down[n.LocalIf] && at.Sub(n.SeenAt) < lostNeighborKept {
			out = append(out, n)
		}
	}
	return out
}
