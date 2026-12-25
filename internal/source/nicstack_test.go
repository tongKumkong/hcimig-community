package source

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

func (p procTree) link(name, to string) {
	p.t.Helper()
	f := filepath.Join(p.root, name)
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.Symlink(to, f); err != nil {
		p.t.Fatal(err)
	}
}

// A server with a bond, a VLAN on it and a bridge on that: both cards were
// reported with the first one's address, and the server's own address
// nowhere.
func TestBondedCardsAndTheAddressAboveThem(t *testing.T) {
	p := procTree{t, t.TempDir()}
	n := "sys/class/net/"
	for _, c := range []string{"eth0", "eth1", "eth2"} {
		p.file(n+c+"/device/vendor", "0x8086")
	}
	p.link(n+"eth0/master", "../bond0")
	p.link(n+"eth1/master", "../bond0")
	p.file(n+"bond0/bonding/slaves", "eth0 eth1\n")
	p.file(n+"bond0/bonding/mode", "802.3ad 4\n")
	p.file(n+"bond0.20/uevent", "DEVTYPE=vlan\n")
	p.file("proc/net/vlan/bond0.20", "bond0.20  VID: 20\t REORDER_HDR: 1\nDevice: bond0\n")
	p.file(n+"br20/brif/bond0.20/state", "3")
	p.file(n+"br20/brif/vnet0/state", "3") // a guest's end: no card below
	p.file(n+"docker0/bridge/x", "")
	p.file("proc/net/bonding/bond0", "Ethernet Channel Bonding Driver\n\nSlave Interface: eth0\nMII Status: up\nPermanent HW addr: 02:00:00:00:00:01\n\nSlave Interface: eth1\nPermanent HW addr: 02:00:00:00:00:02\n")
	const bondMAC = "02:00:00:00:00:01"
	ifs := []netIf{
		{"eth0", bondMAC, nil}, {"eth1", bondMAC, nil}, {"eth2", "02:00:00:00:00:03", []string{"198.51.100.7/24"}},
		{"bond0", bondMAC, []string{"fe80::1/64"}}, {"bond0.20", bondMAC, nil}, {"br20", bondMAC, []string{"192.0.2.10/24"}},
		{"docker0", "02:42:00:00:00:01", []string{"172.17.0.1/16"}}, {"vnet0", "fe:00:00:00:00:09", nil},
	}
	got, notes := nicStack{root: p.root}.nics(ifs)
	want := []inventory.NIC{
		{Name: "eth0", MAC: bondMAC, Addrs: []string{"fe80::1/64", "192.0.2.10/24"}},
		{Name: "eth1", MAC: "02:00:00:00:00:02", UsedMAC: bondMAC},
		{Name: "eth2", MAC: "02:00:00:00:00:03", Addrs: []string{"198.51.100.7/24"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "network cards eth0, eth1 form bond0 (bond, 802.3ad), which holds 192.0.2.10/24 on br20:") {
		t.Fatalf("notes %q", notes)
	}
	// The driver says it: a team has no file in /proc/net/bonding.
	perm := func(c string) string { return map[string]string{"eth1": "02:00:00:00:00:22"}[c] }
	if got, _ := (nicStack{root: p.root, perm: perm}).nics(ifs); got[1].MAC != "02:00:00:00:00:22" || got[0].MAC != bondMAC {
		t.Fatalf("%+v", got)
	}
}

// Where a card sits, in the words the adaptation compares with what Windows
// kept of it.
func TestWhereACardSits(t *testing.T) {
	p := procTree{t, t.TempDir()}
	for _, d := range []struct{ card, dev, ids string }{
		{"eth0", "0000:00:1c.0/0000:02:05.0", "8086 100f"},
		{"eth1", "0000:00:03.0/virtio0", "1af4 1000"},
		{"eth2", "0000:00:14.0/usb1/1-1/1-1:1.0", ""},
	} {
		dir := "sys/devices/pci0000:00/" + d.dev
		p.file(dir+"/uevent", "x")
		p.link("sys/class/net/"+d.card+"/device", "../../../devices/pci0000:00/"+d.dev)
		if v, dev, ok := strings.Cut(d.ids, " "); ok {
			dir = strings.TrimSuffix(dir, "/virtio0")
			p.file(dir+"/vendor", "0x"+v+"\n")
			p.file(dir+"/device", "0x"+dev+"\n")
		}
	}
	for card, want := range map[string]string{"eth0": "0000:02:05.0 8086:100f", "eth1": "0000:00:03.0 1af4:1000", "eth2": "", "eth9": ""} {
		if got := (nicStack{root: p.root}).place(card); got != want {
			t.Errorf("%s: %q, want %q", card, got, want)
		}
	}
}

// Cards that are in no bond keep the address they are used with, also one a
// person gave them, and a card in a bridge gets the bridge's address.
func TestCardsWithoutABond(t *testing.T) {
	p := procTree{t, t.TempDir()}
	p.file("sys/class/net/ens3/device/vendor", "")
	p.link("sys/class/net/ens3/master", "../br0")
	p.link("sys/class/net/br0/lower_ens3", "../ens3")
	asked := func(string) string { t.Error("a card in no bond is asked for its built-in address"); return "" }
	got, notes := nicStack{root: p.root, perm: asked}.nics([]netIf{{"br0", "02:00:00:00:00:0a", []string{"192.0.2.11/24"}}, {"ens3", "02:00:00:00:00:0a", nil}})
	if !reflect.DeepEqual(got, []inventory.NIC{{Name: "ens3", MAC: "02:00:00:00:00:0a", Addrs: []string{"192.0.2.11/24"}}}) || notes != nil {
		t.Fatalf("%+v %q", got, notes)
	}
}
