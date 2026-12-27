package source

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// kept proposes the cards of m and returns the names of those that stay.
func kept(m *inventory.Machine, facts []cardFacts, physical bool) string {
	proposeCards(m, facts, physical)
	var in []string
	for _, n := range m.NICs {
		if n.Left == "" {
			in = append(in, n.Name)
		}
	}
	return strings.Join(in, ",")
}

// A server's /sys/class/net: a port in use, one of a bond with its cable out,
// the bond's other port, idle ports, one with only a made-up address, and the
// management controller's USB card.
func TestCardsOfAPhysicalServer(t *testing.T) {
	sys := t.TempDir()
	link := func(name, link, target string) {
		p := filepath.Join(sys, name, link)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
	}
	m := &inventory.Machine{Platform: "linux"}
	add := func(name, driver, carrier, master string, addrs ...string) {
		link(name, "device/driver", "/bus/drivers/"+driver)
		if master != "" {
			link(name, "master", "../"+master)
		}
		if carrier != "" {
			os.WriteFile(filepath.Join(sys, name, "carrier"), []byte(carrier+"\n"), 0o644)
		}
		m.NICs = append(m.NICs, inventory.NIC{Name: name, MAC: fmt.Sprintf("02:00:00:00:00:%02x", len(m.NICs)), Addrs: addrs})
	}
	add("eno1", "tg3", "1", "", "192.0.2.10/24", "fe80::1/64")
	add("eno2", "tg3", "", "")
	add("eno3", "tg3", "0", "bond0")
	add("eno4", "tg3", "1", "bond0", "192.0.2.20/24") // the bond's (nicstack.go)
	add("ens1f0", "ixgbe", "1", "br0")
	add("ens1f1", "ixgbe", "0", "")
	add("ens1f2", "ixgbe", "0", "", "198.51.100.7/24")
	add("ens1f3", "ixgbe", "1", "", "169.254.10.20/16")
	add("idrac", "cdc_ether", "1", "", "169.254.0.2/24")
	os.MkdirAll(filepath.Join(sys, "br0", "bridge"), 0o755)
	os.MkdirAll(filepath.Join(sys, "bond0", "bonding"), 0o755)
	var facts []cardFacts
	for _, n := range m.NICs {
		facts = append(facts, sysCard(sys, n.Name))
	}
	if got := kept(m, facts, true); got != "eno1,eno4,ens1f0,ens1f2" {
		t.Errorf("kept %s: %+v", got, m.NICs)
	}
	for i, why := range map[int]string{1: "switched off", 2: "another port of bond0", 5: "no cable", 7: "169.254", 8: "management controller"} {
		if !strings.Contains(m.NICs[i].Left, why) {
			t.Errorf("%s left out because %q, want %q", m.NICs[i].Name, m.NICs[i].Left, why)
		}
	}
	// A small computer on a USB card with the same driver, its own port
	// without a cable: that card is no controller's.
	usb := &inventory.Machine{Platform: "linux", NICs: []inventory.NIC{{Name: "ens1f1"}, {Name: "idrac", Addrs: []string{"192.0.2.60/24"}}}}
	if got := kept(usb, []cardFacts{facts[5], facts[8]}, true); got != "idrac" {
		t.Errorf("a computer on a USB card keeps %s", got)
	}
	// A VM keeps its cards, with a link or without.
	vm := &inventory.Machine{Platform: "linux", NICs: append([]inventory.NIC(nil), m.NICs...)}
	if got := kept(vm, facts, false); strings.Count(got, ",") != 8 {
		t.Errorf("a VM keeps %s", got)
	}
	// So does a Linux server started from the boot image: its settings name
	// the cards in order. A Windows server there does not.
	for platform, n := range map[string]int{"linux": 8, "windows": 4} {
		cold := &inventory.Machine{Platform: platform, BootImage: true, NICs: append([]inventory.NIC(nil), m.NICs...)}
		for i := range cold.NICs {
			cold.NICs[i].Left = ""
		}
		if got := kept(cold, facts, true); strings.Count(got, ",") != n {
			t.Errorf("%s started from the image keeps %s", platform, got)
		}
	}
}

// The adapters of real PCs and servers with Windows, names changed.
func TestCardsOfAWindowsMachine(t *testing.T) {
	const pci, vwifi = `PCI\VEN_8086&DEV_15F3\3&1`, `{5D624F94-8850-40C3-A3FA-A4FD2080BAF3}\VWIFIMP_WFD\5&1`
	const nvidia = `{1A3E09BE-1E45-494B-9174-D7385B45BBF5}\NVNET_DEV0373\4&1`
	type a struct {
		name, pnp string
		typ       uint32
		up, dhcp  bool
		ip, gw    string
	}
	for _, c := range []struct {
		name     string
		physical bool
		adapters []a
		want     string
	}{
		{"a laptop on Wi-Fi", true, []a{
			{"Ethernet", pci, 6, false, true, "", ""},
			{"Wi-Fi", `PCI\VEN_8086&DEV_2723\4&1`, 71, true, true, "192.0.2.44", ""},
			{"LAN-Verbindung* 1", vwifi, 71, false, true, "", ""},
			{"LAN-Verbindung* 2", vwifi, 71, false, true, "", ""},
			{"VPN", `ROOT\NET\0000`, 6, true, true, "198.51.100.9", ""},
			{"VirtualBox Host-Only", `ROOT\NET\0001`, 6, true, false, "192.168.56.1", ""},
			{"Bluetooth-Netz", `BTH\MS_BTHPAN\7&1`, 6, false, true, "", ""},
		}, "Wi-Fi"},
		{"a PC on its cable, with Wi-Fi", true, []a{
			{"Ethernet", pci, 6, true, true, "192.0.2.45", ""},
			{"Wi-Fi", `PCI\VEN_8086&DEV_2723\4&1`, 71, true, true, "192.0.2.46", ""},
			{"VMware Network Adapter VMnet8", `ROOT\VMWARE\0001`, 6, true, false, "192.168.77.1", ""},
		}, "Ethernet"},
		{"a docked laptop", true, []a{
			{"Ethernet", pci, 6, false, true, "", ""},
			{"Ethernet 2", `USB\VID_0BDA&PID_8153\0001`, 6, true, true, "192.0.2.47", ""},
		}, "Ethernet 2"},
		{"a server with a team and its controller's card", true, []a{
			{"Team1", `COMPOSITEBUS\MS_IMPLAT_MP\{1}`, 6, true, true, "192.0.2.48", ""},
			{"NIC3", pci, 6, false, true, "", ""},
			{"Backup", pci, 6, false, false, "198.51.100.8", ""},
			{"iDRAC", `USB\VID_413C&PID_A102\0001`, 6, true, false, "169.254.0.2", ""},
		}, "Team1,Backup"},
		{"a Hyper-V host", true, []a{
			{"vEthernet (LAN)", `ROOT\VMS_MP\0000`, 6, true, false, "192.0.2.49", "192.0.2.1"},
			{"vEthernet (internal)", `ROOT\VMS_MP\0001`, 6, true, false, "192.168.9.1", ""},
			{"NIC2", pci, 6, false, true, "", ""},
		}, "vEthernet (LAN)"},
		{"a VM with a VPN and one card disconnected", false, []a{
			{"Ethernet0", pci, 6, true, false, "192.0.2.50", "192.0.2.1"},
			{"Ethernet1", `VMBUS\{F8615163}\{1}`, 6, false, true, "", ""},
			{"OpenVPN TAP", `ROOT\NET\0000`, 6, false, true, "", ""},
		}, "Ethernet0,Ethernet1"},
		{"a workstation whose cards are behind NVIDIA's bus driver", true, []a{
			{"LAN", nvidia, 6, true, false, "192.0.2.51", "192.0.2.1"},
			{"Backup", nvidia, 6, true, false, "198.51.100.10", ""},
			{"Hosted", vwifi, 71, true, false, "192.168.137.1", ""},
		}, "LAN,Backup"},
		{"nothing known of them", true, []a{{"A", "", 6, false, true, "", ""}, {"B", "", 6, false, true, "", ""}}, "A,B"},
	} {
		m := &inventory.Machine{Platform: "windows"}
		var facts []cardFacts
		for _, x := range c.adapters {
			n := inventory.NIC{Name: x.name}
			if x.up && x.ip != "" {
				n.Addrs = []string{x.ip + "/24"}
			}
			m.NICs = append(m.NICs, n)
			said := classKey{guid: "{" + x.name + "}", what: 0x09} // virtual, hidden
			if x.pnp == nvidia {
				said.what = 0x84 // physical, with settings of its own
			}
			facts = append(facts, winCard(x.pnp, inventory.SoftAdapter(said, said.guid, x.pnp), x.typ, x.up, x.dhcp, []string{x.ip}, []string{x.gw}))
		}
		if got := kept(m, facts, c.physical); got != c.want {
			t.Errorf("%s: keeps %s, want %s", c.name, got, c.want)
		}
	}
}

// classKey is the registry of a Windows with one network adapter: what its driver says of it.
type classKey struct {
	guid string
	what byte
}

func (classKey) Keys(string) []string  { return []string{"0007"} }
func (classKey) Names(string) []string { return nil }
func (k classKey) Value(key, name string) []byte {
	switch {
	case !strings.HasSuffix(key, `\0007`):
	case name == "Characteristics":
		return []byte{k.what, 0, 0, 0}
	case name == "NetCfgInstanceId":
		var b []byte
		for _, c := range k.guid {
			b = append(b, byte(c), 0)
		}
		return b
	}
	return nil
}

// By the id of its settings the adaptation finds the adapter that was this card.
func TestCardNamesItsSettings(t *testing.T) {
	nics, _ := goNICs(func(i net.Interface) (cardFacts, bool) { return cardFacts{guid: "{" + i.Name + "}"}, true })
	if len(nics) == 0 {
		t.Skip("this machine has no network card")
	}
	for _, n := range nics {
		if n.GUID != "{"+n.Name+"}" {
			t.Errorf("%s: id %q", n.Name, n.GUID)
		}
	}
	nics, _ = goNICs(nil)
	if b, _ := json.Marshal(nics[0]); strings.Contains(string(b), "guid") {
		t.Errorf("a card without one names it: %s", b)
	}
}

// Windows keeps the address of its last lease: also of a card that has none now, or one that
// it made up itself.
func TestTheAddressOfALease(t *testing.T) {
	for _, c := range []struct {
		addrs        []string
		leased, want string
	}{
		{[]string{"fe80::1/64", "192.0.2.10/24"}, "192.0.2.10", "192.0.2.10"},
		{[]string{"169.254.7.7/16"}, "192.0.2.10", ""},
		{[]string{"192.0.2.10/24"}, "", ""},
		{[]string{"192.0.2.10/24"}, "0.0.0.0", ""},
		{nil, "192.0.2.10", ""},
	} {
		if got := leasedNow(c.addrs, c.leased); got != c.want {
			t.Errorf("%v %q: %q, want %q", c.addrs, c.leased, got, c.want)
		}
	}
}
