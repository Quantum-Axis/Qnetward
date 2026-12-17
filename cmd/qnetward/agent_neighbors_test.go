package main

import (
	"context"
	"net"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"

	"qnetward/internal/platform/snmpfake"
)

// The poller reads LLDP neighbors, matches LLDP's port numbers to interface
// names, and reads them again only after a while. On Cisco gear CDP fills in
// the interfaces LLDP says nothing about.
func TestDevicePollerReadsNeighbors(t *testing.T) {
	coreMAC := []byte{0, 0x1b, 0x21, 1, 2, 3}
	base := snmpfake.Switch("access-1", time.Now(), []snmpfake.Port{
		{Name: "Gi1", SpeedMb: 1000, Up: true}, {Name: "Gi2", SpeedMb: 1000, Up: true}, {Name: "Gi3", SpeedMb: 1000, Up: true},
	})
	lldp := snmpfake.LLDP([]byte{0, 0x1b, 0x21, 9, 9, 9}, map[int]string{101: "Gi1", 102: "Gi2"}, []snmpfake.Neighbor{
		{LocalPort: 101, Chassis: coreMAC, Port: "Gi1/0/48", Name: "core-1.example.com", Address: [4]byte{10, 0, 0, 1}, Capabilities: 0x28},
		{LocalPort: 102, Chassis: []byte{0, 4, 0xf2, 5, 5, 5}, Port: "eth0", Name: "desk-phone", Capabilities: 0x04},
	})
	cdp := func(col int, idx, value string) gosnmp.SnmpPDU {
		return gosnmp.SnmpPDU{Name: oidCDPCache + "." + strconv.Itoa(col) + "." + idx, Type: gosnmp.OctetString, Value: []byte(value)}
	}
	srv := &snmpfake.Server{Community: "public", Data: func(now time.Time) []gosnmp.SnmpPDU {
		return append(append(base(now), lldp...),
			cdp(6, "1.1", "core-1"), cdp(7, "1.1", "GigabitEthernet1/0/48"), // LLDP covers Gi1 already
			cdp(4, "3.1", "\x0a\x00\x00\x07"), cdp(6, "3.1", "edge-2(FOC1234X0AB)"), cdp(7, "3.1", "GigabitEthernet0/1"), cdp(9, "3.1", "\x00\x00\x00\x29"))
	}}
	addr, err := srv.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	host, portStr, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portStr)

	p := newDevicePoller()
	job := deviceJob{DeviceID: 7, Address: host, Port: port, Version: "2c", Community: "public", IntervalSeconds: 60}
	p.sync([]deviceJob{job})
	run := func() deviceSample {
		t.Helper()
		p.runNow(7)
		var wg sync.WaitGroup
		p.startDue(context.Background(), &wg)
		wg.Wait()
		got := p.take(1)
		if len(got) != 1 || got[0].Error != "" {
			t.Fatalf("poll: %+v", got)
		}
		return got[0]
	}

	first := run().Neighbors
	if first == nil || first.ChassisID != "00:1b:21:09:09:09" {
		t.Fatalf("neighbors: %+v", first)
	}
	want := []deviceNeighbor{
		{LocalIf: "Gi1", Protocol: "lldp", ChassisID: "00:1b:21:01:02:03", PortID: "Gi1/0/48", Name: "core-1.example.com", Address: "10.0.0.1", Capabilities: []string{"bridge", "router"}},
		{LocalIf: "Gi2", Protocol: "lldp", ChassisID: "00:04:f2:05:05:05", PortID: "eth0", Name: "desk-phone", Capabilities: []string{"phone"}},
		{LocalIf: "Gi3", Protocol: "cdp", PortID: "GigabitEthernet0/1", Name: "edge-2", Address: "10.0.0.7", Capabilities: []string{"router", "bridge"}},
	}
	if !reflect.DeepEqual(first.List, want) {
		t.Fatalf("got  %+v\nwant %+v", first.List, want)
	}
	if again := run(); again.Neighbors != nil {
		t.Fatalf("neighbors are read every few minutes, not every poll: %+v", again.Neighbors)
	}
	if live := p.poll(context.Background(), job, false); live.Neighbors != nil {
		t.Fatal("Live mode polls skip neighbors")
	}
}

func TestDeviceWithoutLLDP(t *testing.T) {
	srv := &snmpfake.Server{Community: "public", Data: snmpfake.Switch("plain", time.Now(), []snmpfake.Port{{Name: "Gi1", Up: true}})}
	addr, err := srv.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	host, portStr, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portStr)
	s := newDevicePoller().poll(context.Background(), deviceJob{DeviceID: 1, Address: host, Port: port, Version: "2c", Community: "public"}, true)
	if !s.Reachable || s.Neighbors == nil || len(s.Neighbors.List) != 0 {
		t.Fatalf("an empty list, not an error: %+v", s)
	}
}

func TestLLDPID(t *testing.T) {
	for _, c := range []struct {
		mac, network bool
		in           string
		want         string
	}{
		{true, false, "\x00\x1b\x21\x01\x02\x03", "00:1b:21:01:02:03"},
		{false, true, "\x01\x0a\x00\x00\x02", "10.0.0.2"},
		{false, false, "Gi1/0/1", "Gi1/0/1"},
		{false, false, "\x00\xff", "00ff"},
	} {
		if got := lldpID(c.mac, c.network, []byte(c.in)); got != c.want {
			t.Errorf("lldpID(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
