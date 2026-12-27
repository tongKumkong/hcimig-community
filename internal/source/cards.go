package source

import (
	"net"
	"os"
	"path/filepath"
	"strings"

	"hcimig/internal/inventory"
)

// Which network cards of a machine become cards of its new VM.
//
// The system lists more than the cards the machine works with: a server has
// ports without a cable, the ports of a bond, the USB card of its management
// controller; a PC has Wi-Fi, Wi-Fi Direct, VPN and virtual machine adapters.
// A connected card for each of them gives the new VM several addresses and
// default routes in one network, and on Sangfor HCI cards times cores above
// the memory in GB can end at a black screen.
//
// So the reader proposes: NIC.Left says why a card needs none on the new VM.
// Nothing is dropped from the list; the manager says what is left out, and a
// person can choose otherwise. What an adapter is decides, never its name.

// cardFacts is what the system knows of one adapter.
type cardFacts struct {
	kind string // "port", "wifi", "virtual" or "controller"; "" when nothing is known (then it stays)
	link string // "up", "down" (no cable), "off" (the system has it switched off); "" not known
	// fixed: it has a fixed address, on a virtual adapter one with a default
	// gateway; team: a virtual adapter that stands for the cards under it.
	fixed, team bool
	master      string // the bond or team it is a port of
	guid        string // under which its Windows keeps its settings
	leased      string // Windows: the address that a DHCP server gave it last
	gateway     string // NIC.Gateway, from a system that says it here (Windows)
}

// proposeCards sets NIC.Left. physical: the machine is a computer, not a VM:
// a VM's own cards all stay, with a link or without.
func proposeCards(m *inventory.Machine, facts []cardFacts, physical bool) {
	if len(facts) != len(m.NICs) || len(m.NICs) < 2 {
		return
	}
	if m.BootImage && m.Platform != "windows" {
		// Started from the boot image: the system's own names of the cards
		// are only in its settings, and those are matched in order. With a
		// port missing the next one would get its name and its address.
		return
	}
	portOf := map[string]int{} // the port that stays for a bond: the one its addresses are listed with
	left := make([]string, len(m.NICs))
	for i, n := range m.NICs {
		f := facts[i]
		usable, automatic := addrKinds(n.Addrs)
		switch {
		case f.kind == "" || f.team:
		case f.kind == "virtual":
			if !f.fixed {
				left[i] = "not a card of the machine but an adapter of a program: a VPN, virtual machines, Wi-Fi Direct"
			}
		case !physical:
		case f.kind == "controller":
			left[i] = "the USB card of the server's management controller"
		case f.master != "":
			k, ok := portOf[f.master]
			if !ok || usable {
				portOf[f.master] = i
			}
			if !usable {
				k = i
			}
			if ok {
				left[k] = "another port of " + f.master
			}
		case f.kind == "wifi" && !f.fixed:
			left[i] = "Wi-Fi, and the machine has another card in use"
		case f.fixed || usable:
		case automatic:
			left[i] = "only an address of its own making (169.254.…): nothing reaches it"
		case f.link == "down":
			left[i] = "no cable in it and no address"
		case f.link == "off" && !m.BootImage:
			left[i] = "switched off in the system, and no address"
		}
	}
	kept := false
	for i := range left {
		kept = kept || left[i] == ""
	}
	if !kept {
		// A PC on Wi-Fi, or a machine without any link now: one card.
		best, rank := 0, -1
		for i, n := range m.NICs {
			usable, _ := addrKinds(n.Addrs)
			r := 0
			switch k := facts[i].kind; {
			case k != "virtual" && usable:
				r = 4 // also a USB card that only looks like a controller's
			case (k == "wifi" || k == "port") && facts[i].link == "up":
				r = 3
			case k == "port":
				r = 2
			case k == "wifi":
				r = 1
			}
			if r > rank {
				best, rank = i, r
			}
		}
		left[best] = ""
	}
	for i := range left {
		m.NICs[i].Left = left[i]
	}
}

// leasedNow: leased, where it is among the card's addresses now: Windows keeps the last one also
// of a card that has lost it.
func leasedNow(addrs []string, leased string) string {
	for _, a := range addrs {
		if ip, _, err := net.ParseCIDR(a); err == nil && leased != "" && ip.Equal(net.ParseIP(leased)) {
			return ip.String()
		}
	}
	return ""
}

// addrKinds: whether one of the addresses can be reached from elsewhere, and
// whether there are only IPv4 addresses that a system without DHCP makes up.
func addrKinds(addrs []string) (usable, automatic bool) {
	for _, a := range addrs {
		ip, _, err := net.ParseCIDR(a)
		if err != nil {
			ip = net.ParseIP(a)
		}
		switch {
		case ip == nil || !ip.IsGlobalUnicast():
			automatic = automatic || ip != nil && ip.To4() != nil && ip.IsLinkLocalUnicast()
		default:
			usable = true
		}
	}
	return usable, automatic && !usable
}

// sysCard reads the facts of a Linux interface from sys ("/sys/class/net").
func sysCard(sys, name string) cardFacts {
	at := filepath.Join(sys, name)
	base := func(link string) string {
		t, err := os.Readlink(filepath.Join(at, link))
		if err != nil {
			return ""
		}
		return filepath.Base(t)
	}
	has := func(p string) bool { _, err := os.Stat(filepath.Join(at, p)); return err == nil }
	f := cardFacts{kind: "port"}
	switch base("device/driver") {
	case "cdc_ether", "cdc_eem", "rndis_host":
		f.kind = "controller"
	}
	if has("wireless") || has("phy80211") {
		f.kind = "wifi"
	}
	// The file cannot be read while the interface is switched off.
	switch b, err := os.ReadFile(filepath.Join(at, "carrier")); {
	case err != nil:
		f.link = "off"
	case strings.TrimSpace(string(b)) == "1":
		f.link = "up"
	default:
		f.link = "down"
	}
	// A port of a bridge or of Open vSwitch is a card of its own.
	if ma := base("master"); ma != "" && ma != "ovs-system" {
		if _, err := os.Stat(filepath.Join(sys, ma, "bridge")); err != nil {
			f.master = ma
		}
	}
	return f
}

// winCard makes the facts of a Windows adapter from its settings: the id of
// its device (PnPInstanceID), whether it is made by software
// (inventory.SoftAdapter), its interface type, whether it has a link, whether
// DHCP is on, its fixed addresses and gateways.
func winCard(pnp string, soft bool, typ uint32, up, dhcp bool, ips, gws []string) cardFacts {
	f := cardFacts{link: "down"}
	if up {
		f.link = "up"
	}
	set := func(l []string) bool {
		for _, a := range l {
			if ip := net.ParseIP(strings.TrimSpace(a)); ip != nil && ip.IsGlobalUnicast() {
				return true
			}
		}
		return false
	}
	pnp = strings.ToUpper(pnp)
	switch {
	case pnp == "":
		return cardFacts{}
	case strings.HasPrefix(pnp, `COMPOSITEBUS\MS_IMPLAT_MP`):
		f.kind, f.team = "virtual", true
	case soft:
		f.kind = "virtual"
	case typ == 71 || typ == 243 || typ == 244: // Wi-Fi, mobile broadband
		f.kind = "wifi"
	default:
		f.kind = "port"
	}
	f.fixed = !dhcp && set(ips) && (f.kind != "virtual" || set(gws))
	return f
}
