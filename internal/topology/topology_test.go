package topology

import (
	"encoding/json"
	"testing"

	"qnetward/internal/store"
)

func device(id, agent int64, name, address, chassis string, ifs []store.DeviceIf, neighbors ...store.DeviceNeighbor) store.NetworkDevice {
	sys, _ := json.Marshal(store.DeviceSys{Name: name + ".example.com"})
	raw, _ := json.Marshal(ifs)
	return store.NetworkDevice{ID: id, AgentID: &agent, Name: name, Address: address, ChassisID: chassis, Enabled: true, Status: "up",
		Sys: sys, Interfaces: raw, Neighbors: neighbors, NeighborsRead: true}
}

func port(name, descr, oper string, out float64) store.DeviceIf {
	return store.DeviceIf{Name: name, Descr: descr, Admin: "up", Oper: oper, SpeedBps: 1e9, OutBps: out, InBps: out / 2, HasRates: true}
}

// Both ends of a cable describe it, each in its own words; the map has one
// link. Two cables between the same switches are two links.
func TestBuildMergesBothEnds(t *testing.T) {
	core := device(1, 7, "core", "10.0.0.1", "aa", []store.DeviceIf{port("Gi1", "GigabitEthernet1", "up", 100), port("Gi2", "GigabitEthernet2", "down", 0)},
		store.DeviceNeighbor{LocalIf: "Gi1", ChassisID: "BB", PortID: "Te1", Capabilities: []string{"bridge"}},
		store.DeviceNeighbor{LocalIf: "Gi2", ChassisID: "bb", PortID: "something odd"})
	access := device(2, 7, "access", "10.0.0.2", "bb", []store.DeviceIf{port("Te1", "TenGig1", "up", 50), port("Te2", "TenGig2", "up", 0)},
		store.DeviceNeighbor{LocalIf: "Te1", ChassisID: "aa", PortDescr: "GigabitEthernet1"},
		store.DeviceNeighbor{LocalIf: "Te2", ChassisID: "aa", PortID: "Gi2"},
		store.DeviceNeighbor{LocalIf: "Te1", ChassisID: "cc", PortID: "eth0", Name: "phone-1", Capabilities: []string{"bridge", "phone"}})
	g := Build([]store.NetworkDevice{core, access})
	if len(g.Nodes) != 3 || len(g.Links) != 3 || g.Unread != 0 {
		t.Fatalf("want 3 nodes and 3 links, got %+v", g)
	}
	l := g.Links[0]
	if l.A.Node != "device-1" || l.A.Interface != "Gi1" || l.B.Node != "device-2" || l.B.Interface != "Te1" || l.Status != "up" || l.ABps != 100 || l.BBps != 50 {
		t.Fatalf("first cable: %+v", l)
	}
	if l := g.Links[1]; l.A.Interface != "Gi2" || l.B.Interface != "Te2" || l.Status != "down" {
		t.Fatalf("second cable gets its far end from the other side, and is down if either end is: %+v", l)
	}
	if g.Nodes[1].Kind != "switch" || g.Nodes[2].Kind != "phone" || g.Nodes[2].Status != "discovered" || g.Nodes[2].Name != "phone-1" {
		t.Fatalf("nodes: %+v", g.Nodes)
	}
}

// Addresses and names repeat across sites, so they only match within one
// agent's devices, and never when two devices fit.
func TestBuildDoesNotGuess(t *testing.T) {
	seen := store.DeviceNeighbor{LocalIf: "Gi1", Protocol: "cdp", Name: "edge", Address: "10.0.0.9"}
	here := device(1, 7, "core", "10.0.0.1", "", nil, seen)
	otherSite := device(2, 8, "edge", "10.0.0.9", "", nil)
	if g := Build([]store.NetworkDevice{here, otherSite}); len(g.Nodes) != 3 || g.Links[0].B.Node == "device-2" {
		t.Fatalf("another site's device is not the neighbor: %+v", g)
	}
	sameSite := device(3, 7, "edge", "10.0.0.9", "", nil)
	if g := Build([]store.NetworkDevice{here, otherSite, sameSite}); g.Links[0].B.Node != "device-3" {
		t.Fatalf("the device behind the same agent is: %+v", g.Links)
	}
	twins := []store.NetworkDevice{device(1, 7, "core", "10.0.0.1", "", nil, store.DeviceNeighbor{LocalIf: "Gi1", Name: "switch"}),
		device(2, 7, "switch", "10.0.0.2", "", nil), device(3, 7, "switch", "10.0.0.3", "", nil)}
	if g := Build(twins); len(g.Nodes) != 4 {
		t.Fatalf("two devices fit, so neither is picked: %+v", g)
	}
	// Two switches that hear the same unknown machine share one node.
	a := device(1, 7, "a", "10.0.0.1", "", nil, store.DeviceNeighbor{LocalIf: "1", ChassisID: "zz"})
	b := device(2, 7, "b", "10.0.0.2", "", nil, store.DeviceNeighbor{LocalIf: "1", ChassisID: "ZZ"})
	if g := Build([]store.NetworkDevice{a, b}); len(g.Nodes) != 3 || len(g.Links) != 2 {
		t.Fatalf("one node for a shared neighbor: %+v", g)
	}
}

// An unreachable device's last readings say nothing about now.
func TestUnreachableDeviceLinks(t *testing.T) {
	a := device(1, 7, "a", "10.0.0.1", "aa", []store.DeviceIf{port("1", "", "up", 10)}, store.DeviceNeighbor{LocalIf: "1", Name: "x"})
	a.Status = "down"
	if l := Build([]store.NetworkDevice{a}).Links[0]; l.Status != "unknown" || l.HasRates {
		t.Fatalf("stale: %+v", l)
	}
}
