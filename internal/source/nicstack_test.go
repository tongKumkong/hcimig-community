package source

import (
	"fmt"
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
	p.file("proc/net/vlan/config", "VLAN Dev name	 | VLAN ID\nName-Type: VLAN_NAME_TYPE_RAW_PLUS_VID_NO_PAD\nbond0.20       | 20  | bond0\n")
	p.file(n+"bond0.20/brport/state", "3")
	p.file(n+"br20/brif/bond0.20/state", "3")
	p.file(n+"br20/brif/vnet0/state", "3") // a guest's end: no card below
	p.file(n+"docker0/bridge/x", "")
	p.file("proc/net/bonding/bond0", "Ethernet Channel Bonding Driver\n\nSlave Interface: eth0\nMII Status: up\nPermanent HW addr: 02:00:00:00:00:01\n\nSlave Interface: eth1\nPermanent HW addr: 02:00:00:00:00:02\n")
	const bondMAC = "02:00:00:00:00:01"
	ifs := []netIf{
		{name: "eth0", mac: bondMAC}, {name: "eth1", mac: bondMAC},
		{name: "eth2", mac: "02:00:00:00:00:03", addrs: []string{"198.51.100.7/24"}, leased: "198.51.100.7"},
		{name: "bond0", mac: bondMAC, addrs: []string{"fe80::1/64"}}, {name: "bond0.20", mac: bondMAC},
		{name: "br20", mac: bondMAC, addrs: []string{"192.0.2.10/24"}, leased: "192.0.2.10", gw: "192.0.2.1"},
		{name: "docker0", mac: "02:42:00:00:00:01", addrs: []string{"172.17.0.1/16"}}, {name: "vnet0", mac: "fe:00:00:00:00:09"},
	}
	got, notes := nicStack{root: p.root}.nics(ifs)
	want := []inventory.NIC{
		{Name: "eth0", MAC: bondMAC, Addrs: []string{"fe80::1/64", "192.0.2.10/24"}, DHCP: "192.0.2.10", Gateway: "192.0.2.1",
			Within: &inventory.Within{Tagged: "20", On: map[string]int{"192.0.2.10": 20}}},
		{Name: "eth1", MAC: "02:00:00:00:00:02", UsedMAC: bondMAC, Within: &inventory.Within{Tagged: "20"}},
		{Name: "eth2", MAC: "02:00:00:00:00:03", Addrs: []string{"198.51.100.7/24"}, DHCP: "198.51.100.7", Within: &inventory.Within{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "network cards eth0, eth1 form bond0 (bond, 802.3ad). Its addresses: 192.0.2.10/24 on br20. The new VM keeps the bond.") {
		t.Fatalf("notes %q", notes)
	}
	// The driver says it: a team has no file in /proc/net/bonding.
	perm := func(c string) string { return map[string]string{"eth1": "02:00:00:00:00:22"}[c] }
	if got, _ := (nicStack{root: p.root, perm: perm}).nics(ifs); got[1].MAC != "02:00:00:00:00:22" || got[0].MAC != bondMAC {
		t.Fatalf("%+v", got)
	}
}

// The gateway of a hotel's guests: one card with an address of its own and a VLAN for every
// room. The number of an address was dropped, so the new VM got one network for it all.
func TestManyVLANsOnOneCard(t *testing.T) {
	p := procTree{t, t.TempDir()}
	n := "sys/class/net/"
	p.file(n+"eth0/device/vendor", "")
	p.file(n+"eth1/device/vendor", "")
	config := "VLAN Dev name	 | VLAN ID\nName-Type: VLAN_NAME_TYPE_RAW_PLUS_VID_NO_PAD\n"
	ifs := []netIf{{name: "eth0", mac: "02:00:00:00:00:01", addrs: []string{"192.0.2.20/24"}}, {name: "eth1", mac: "02:00:00:00:00:02"}}
	add := func(name, on string, id int, down bool, addrs ...string) {
		p.link(n+name+"/lower_"+on, "../"+on)
		config += fmt.Sprintf("%-15s| %d  | %s\n", name, id, on)
		ifs = append(ifs, netIf{name: name, mac: "02:00:00:00:00:01", addrs: addrs, down: down})
	}
	for id := 100; id < 320; id++ {
		add(fmt.Sprintf("eth0.%d", id), "eth0", id, false, fmt.Sprintf("10.%d.0.1/24", id-100))
	}
	add("eth0.10", "eth0", 10, false, "198.51.100.1/24", "198.51.100.2/24")
	add("eth0.20", "eth0", 20, true)
	add("eth0.10.7", "eth0.10", 7, false, "203.0.113.1/24") // its frames carry two numbers
	p.file(n+"eth1/brport/state", "3")
	p.link(n+"br0/lower_eth1", "../eth1")
	ifs = append(ifs, netIf{name: "br0", addrs: []string{"203.0.113.9/24"}})
	p.file("proc/net/vlan/config", config)
	got, _ := nicStack{root: p.root}.nics(ifs)
	if len(got) != 2 || len(got[0].Addrs) != 224 {
		t.Fatalf("%+v", got)
	}
	w := got[0].Within
	if w.Tagged != "10,100-319" || w.Others || len(w.On) != 223 || w.On["10.219.0.1"] != 319 || w.On["198.51.100.2"] != 10 {
		t.Errorf("eth0: %q, others %v, %d addresses in VLANs", w.Tagged, w.Others, len(w.On))
	}
	if id, ok := w.On["203.0.113.1"]; !ok || id != 0 {
		t.Errorf("an address behind two numbers: %d, %v", id, ok)
	}
	if _, ok := w.On["192.0.2.20"]; ok {
		t.Error("the card's own address is in no VLAN")
	}
	if w := got[1].Within; !reflect.DeepEqual(w, &inventory.Within{Others: true}) {
		t.Errorf("a card in a bridge: %+v", w)
	}
}

// The default route's router of each interface, the preferred one of two; no other
// route's, and none that has no router.
func TestDefaultRouters(t *testing.T) {
	got, _ := defaultRouters(`Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	00000000	FE0200C0	0003	0	0	200	00000000	0	0	0
eth0	00000000	010200C0	0003	0	0	100	00000000	0	0	0
eth0	000200C0	00000000	0001	0	0	100	00FFFFFF	0	0	0
eth1	0000000A	016433C6	0003	0	0	0	000000FF	0	0	0
ppp0	00000000	00000000	0001	0	0	0	00000000	0	0	0
br20	00000000	016433C6	0003	0	0	0	00000000	0	0	0
`)
	if want := (map[string]string{"eth0": "192.0.2.1", "br20": "198.51.100.1"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
}

// Two networks of which each gave a way out with the same metric.
func TestWaysOut(t *testing.T) {
	const eth0, eth1 = "eth0	00000000	010200C0	0003	0	0	1024	00000000	0	0	0\n", "eth1	00000000	016433C6	0003	0	0	1024	00000000	0	0	0\n"
	for text, want := range map[string]string{
		eth0 + eth1: "eth0 eth1",
		eth0:        "eth0",
		eth0 + strings.Replace(eth1, "1024", "100", 1):                 "eth1",
		eth0 + eth1 + strings.Replace(eth1, "1024", "100", 1):          "eth1",
		eth0 + "eth1	0000000A	016433C6	0003	0	0	1024	000000FF	0	0	0\n": "eth0",
		"": "",
	} {
		if got := strings.Join(waysOut(text), " "); got != want {
			t.Errorf("%q, want %q, of\n%s", got, want, text)
		}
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

// A bridge has a MAC address of its own where systemd gives it one (Debian 12, Ubuntu 24.04), and
// so has a macvlan: the machine answers with that for the addresses on it. The one of a virtual
// router (VRRP) is not only this machine's.
func TestWhatStandsOnACardAnswersWithItsOwnMAC(t *testing.T) {
	p := procTree{t, t.TempDir()}
	p.file("sys/class/net/ens3/device/vendor", "")
	p.link("sys/class/net/br0/lower_ens3", "../ens3")
	p.link("sys/class/net/shim0/lower_ens3", "../ens3")
	p.link("sys/class/net/vrrp.51/lower_ens3", "../ens3")
	got, _ := nicStack{root: p.root}.nics([]netIf{
		{name: "br0", mac: "b6:d1:7e:de:ce:ef", addrs: []string{"192.0.2.11/24", "192.0.2.12/24"}}, {name: "ens3", mac: "02:00:00:00:00:0a"},
		{name: "shim0", mac: "ca:ff:89:29:cc:fd", addrs: []string{"192.0.2.13/32"}},
		{name: "vrrp.51", mac: "00:00:5e:00:01:33", addrs: []string{"192.0.2.14/32"}}})
	if len(got) != 1 || !reflect.DeepEqual(got[0].AboveMACs, []string{"b6:d1:7e:de:ce:ef", "ca:ff:89:29:cc:fd"}) || len(got[0].Addrs) != 4 {
		t.Fatalf("%+v", got)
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
	got, notes := nicStack{root: p.root, perm: asked}.nics([]netIf{{name: "br0", mac: "02:00:00:00:00:0a", addrs: []string{"192.0.2.11/24"}}, {name: "ens3", mac: "02:00:00:00:00:0a"}})
	if !reflect.DeepEqual(got, []inventory.NIC{{Name: "ens3", MAC: "02:00:00:00:00:0a", Addrs: []string{"192.0.2.11/24"}, Within: &inventory.Within{}}}) || notes != nil {
		t.Fatalf("%+v %q", got, notes)
	}
}
