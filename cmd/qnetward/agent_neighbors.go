package main

import (
	"encoding/hex"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gosnmp/gosnmp"
)

// deviceNeighbor is another machine a device hears on one of its interfaces,
// from LLDP or, on Cisco gear, CDP.
type deviceNeighbor struct {
	LocalIf      string   `json:"local_if"`
	Protocol     string   `json:"protocol"` // lldp or cdp
	ChassisID    string   `json:"chassis_id,omitempty"`
	PortID       string   `json:"port_id,omitempty"`
	PortDescr    string   `json:"port_descr,omitempty"`
	Name         string   `json:"name,omitempty"`
	Descr        string   `json:"descr,omitempty"`
	Address      string   `json:"address,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
}

// deviceNeighbors is one reading of a device's neighbor tables.
type deviceNeighbors struct {
	ChassisID string           `json:"chassis_id"` // the device's own LLDP identity
	List      []deviceNeighbor `json:"list"`
}

const (
	oidLLDPLocal   = "1.0.8802.1.1.2.1.3"
	oidLLDPRemote  = "1.0.8802.1.1.2.1.4.1.1"
	oidLLDPAddress = "1.0.8802.1.1.2.1.4.2.1"
	oidCDPCache    = "1.3.6.1.4.1.9.9.23.1.2.1.1"
	ciscoObjectID  = "1.3.6.1.4.1.9."

	// neighborsEvery is how often neighbors are read. Cabling changes rarely,
	// and the tables would only add load to every poll.
	neighborsEvery = 5 * time.Minute
	neighborsMax   = 256
)

// LLDP's capability bits, most significant first.
var lldpCapabilities = []string{"other", "repeater", "bridge", "ap", "router", "phone", "cable", "station"}

// CDP's capability bits, by value.
var cdpCapabilities = []struct {
	bit  byte
	name string
}{{0x01, "router"}, {0x02, "bridge"}, {0x08, "bridge"}, {0x10, "station"}, {0x40, "repeater"}, {0x80, "phone"}}

// readNeighbors reads who a device is connected to. It returns nil when the
// tables couldn't be read, so the console keeps what it knew. A device without
// LLDP or CDP answers with empty tables and gets an empty list.
func readNeighbors(g *gosnmp.GoSNMP, sys *deviceSys, ifs []deviceIf) *deviceNeighbors {
	out := &deviceNeighbors{List: []deviceNeighbor{}}

	type localPort struct {
		subtype   int
		id, descr string
	}
	ports := map[int]*localPort{}
	chassisSubtype := 0
	var chassis []byte
	err := g.BulkWalk(oidLLDPLocal, func(v gosnmp.SnmpPDU) error {
		rest := oidSuffix(v.Name, oidLLDPLocal)
		switch {
		case len(rest) == 2 && rest[0] == 1:
			chassisSubtype = pduInt(v)
		case len(rest) == 2 && rest[0] == 2:
			chassis = pduBytes(v)
		case len(rest) == 4 && rest[0] == 7 && rest[1] == 1:
			p := ports[rest[3]]
			if p == nil {
				p = &localPort{}
				ports[rest[3]] = p
			}
			switch rest[2] {
			case 2:
				p.subtype = pduInt(v)
			case 3:
				// The subtype column comes first in a walk, so it's known here.
				p.id = lldpID(p.subtype == 3, p.subtype == 4, pduBytes(v))
			case 4:
				p.descr = clipStr(pduString(v), 120)
			}
		}
		return nil
	})
	if err != nil {
		return nil
	}
	out.ChassisID = lldpID(chassisSubtype == 4, chassisSubtype == 5, chassis)

	byName, byIndex := map[string]string{}, map[int]string{}
	for _, f := range ifs {
		byIndex[f.Index] = f.Name
		byName[f.Descr] = f.Name
	}
	for _, f := range ifs {
		byName[f.Name] = f.Name
	}
	// LLDP numbers ports its own way; match them to the interface list by name
	// and only then by number, which most but not all devices keep the same.
	localName := func(port int) string {
		p := ports[port]
		if p != nil {
			for _, s := range []string{p.id, p.descr} {
				if n := byName[s]; s != "" && n != "" {
					return n
				}
			}
		}
		if n := byIndex[port]; n != "" {
			return n
		}
		if p != nil && p.descr != "" {
			return p.descr
		}
		return "port " + strconv.Itoa(port)
	}

	type remote struct {
		n                        deviceNeighbor
		chassisSub, portSub, key int
		chassis, port            []byte
	}
	remotes := map[[2]int]*remote{}
	err = g.BulkWalk(oidLLDPRemote, func(v gosnmp.SnmpPDU) error {
		rest := oidSuffix(v.Name, oidLLDPRemote)
		if len(rest) != 4 { // column, time mark, local port, index
			return nil
		}
		k := [2]int{rest[2], rest[3]}
		r := remotes[k]
		if r == nil {
			if len(remotes) >= neighborsMax {
				return nil
			}
			r = &remote{key: rest[2]}
			remotes[k] = r
		}
		switch rest[0] {
		case 4:
			r.chassisSub = pduInt(v)
		case 5:
			r.chassis = pduBytes(v)
		case 6:
			r.portSub = pduInt(v)
		case 7:
			r.port = pduBytes(v)
		case 8:
			r.n.PortDescr = clipStr(pduString(v), 120)
		case 9:
			r.n.Name = clipStr(pduString(v), 120)
		case 10:
			r.n.Descr = clipStr(pduString(v), 200)
		case 12:
			if b := pduBytes(v); len(b) > 0 {
				for i, name := range lldpCapabilities {
					if b[0]&(0x80>>i) != 0 {
						r.n.Capabilities = append(r.n.Capabilities, name)
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil
	}
	if len(remotes) > 0 {
		// Management addresses are in the row's index: time mark, local port,
		// index, address family, length, address. Not every device fills them.
		_ = g.BulkWalk(oidLLDPAddress, func(v gosnmp.SnmpPDU) error {
			rest := oidSuffix(v.Name, oidLLDPAddress)
			if len(rest) == 10 && rest[4] == 1 && rest[5] == 4 {
				if r := remotes[[2]int{rest[2], rest[3]}]; r != nil && r.n.Address == "" {
					r.n.Address = net.IPv4(byte(rest[6]), byte(rest[7]), byte(rest[8]), byte(rest[9])).String()
				}
			}
			return nil
		})
	}
	heard := map[string]bool{}
	for _, r := range remotes {
		r.n.Protocol = "lldp"
		r.n.LocalIf = localName(r.key)
		r.n.ChassisID = lldpID(r.chassisSub == 4, r.chassisSub == 5, r.chassis)
		r.n.PortID = lldpID(r.portSub == 3, r.portSub == 4, r.port)
		heard[r.n.LocalIf] = true
		out.List = append(out.List, r.n)
	}

	// Many Cisco switches ship with CDP on and LLDP off. Where both run, LLDP
	// says the same and more.
	if sys != nil && strings.HasPrefix(sys.ObjectID+".", ciscoObjectID) {
		for _, n := range readCDP(g, byIndex) {
			if !heard[n.LocalIf] && len(out.List) < neighborsMax {
				out.List = append(out.List, n)
			}
		}
	}
	sort.Slice(out.List, func(a, b int) bool {
		x, y := out.List[a], out.List[b]
		if x.LocalIf != y.LocalIf {
			return x.LocalIf < y.LocalIf
		}
		return x.ChassisID+x.Name+x.PortID < y.ChassisID+y.Name+y.PortID
	})
	return out
}

func readCDP(g *gosnmp.GoSNMP, ifNames map[int]string) []deviceNeighbor {
	rows := map[[2]int]*deviceNeighbor{}
	_ = g.BulkWalk(oidCDPCache, func(v gosnmp.SnmpPDU) error {
		rest := oidSuffix(v.Name, oidCDPCache)
		if len(rest) != 3 { // column, interface index, device index
			return nil
		}
		k := [2]int{rest[1], rest[2]}
		n := rows[k]
		if n == nil {
			if len(rows) >= neighborsMax {
				return nil
			}
			n = &deviceNeighbor{Protocol: "cdp", LocalIf: ifNames[rest[1]]}
			rows[k] = n
		}
		switch rest[0] {
		case 4:
			if b := pduBytes(v); len(b) == 4 {
				n.Address = net.IP(b).String()
			}
		case 6:
			// Some devices add a serial number: "core-1(FOC1234X0AB)".
			name, _, _ := strings.Cut(pduString(v), "(")
			n.Name = clipStr(name, 120)
		case 7:
			n.PortID = clipStr(pduString(v), 120)
		case 8:
			n.Descr = clipStr(pduString(v), 200)
		case 9:
			if b := pduBytes(v); len(b) > 0 {
				for _, c := range cdpCapabilities {
					if b[len(b)-1]&c.bit != 0 && !contains(n.Capabilities, c.name) {
						n.Capabilities = append(n.Capabilities, c.name)
					}
				}
			}
		}
		return nil
	})
	out := make([]deviceNeighbor, 0, len(rows))
	for _, n := range rows {
		if n.LocalIf != "" && n.Name != "" {
			out = append(out, *n)
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// oidSuffix is the part of an OID after root, as numbers; nil if it isn't
// below root.
func oidSuffix(name, root string) []int {
	rest, ok := strings.CutPrefix(strings.TrimPrefix(name, "."), root+".")
	if !ok {
		return nil
	}
	parts := strings.Split(rest, ".")
	out := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil
		}
		out[i] = n
	}
	return out
}

func pduInt(v gosnmp.SnmpPDU) int { return int(gosnmp.ToBigInt(v.Value).Int64()) }

func pduBytes(v gosnmp.SnmpPDU) []byte {
	switch val := v.Value.(type) {
	case []byte:
		return val
	case string:
		return []byte(val)
	}
	return nil
}

// lldpID writes an LLDP chassis or port identifier as text: a MAC address, a
// network address (a family byte, then the address), or a plain name.
func lldpID(mac, network bool, b []byte) string {
	if mac && len(b) == 6 {
		return net.HardwareAddr(b).String()
	}
	if network && len(b) == 5 && b[0] == 1 {
		return net.IP(b[1:]).String()
	}
	for _, c := range b {
		if c < 0x20 || c > 0x7e {
			return clipStr(hex.EncodeToString(b), 120)
		}
	}
	return clipStr(string(b), 120)
}
