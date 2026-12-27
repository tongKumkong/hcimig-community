package source

import (
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// A server with two cards, one in a bond, whose second address and two of whose routes
// somebody typed years ago.
func TestNetworkSetByHand(t *testing.T) {
	line := func(dev, ip, more string) string {
		return "2: " + dev + "    inet " + ip + " brd 192.0.2.255 scope global " + more + dev + `\       valid_lft forever preferred_lft forever`
	}
	fixed := strings.Join([]string{`1: lo    inet 127.0.0.1/8 scope host lo\       valid_lft forever preferred_lft forever`,
		line("eth0", "192.0.2.10/24", ""), line("eth0", "192.0.2.11/24", "secondary "), line("bond0.7@bond0", "198.51.100.5/24", ""),
		line("docker0", "172.17.0.1/16", ""), line("eth0", "169.254.3.4/16", "")}, "\n")
	routes := strings.Join([]string{"default via 192.0.2.254 dev eth0", "10.1.0.0/16 via 192.0.2.252 dev eth0", "10.2.0.0/16 via 192.0.2.253 dev eth0 metric 5",
		"10.3.0.0/16 via 198.51.100.1 dev bond0.7", "10.42.1.0/24 via 10.42.1.0 dev flannel.1 onlink", "203.0.113.9 via 192.0.2.252 dev eth0", "10.9.0.0/16 dev eth0 scope link",
		"10.7.0.0/16 via 192.0.2.254 dev eth0"}, "\n")
	addr := func(ip, dev string) inventory.ByHand {
		return inventory.ByHand{What: "IP address " + ip + " on " + dev + ", set by hand", Fix: "add it to the network settings of that card"}
	}
	route := func(to, via string) inventory.ByHand {
		return inventory.ByHand{What: "route to " + to + " through " + via + ", set by hand", Fix: "add it to the network settings"}
	}
	base := map[string]string{
		"etc/sysconfig/network-scripts/ifcfg-eth0": "IPADDR=192.0.2.10\nPREFIX=24\nGATEWAY=192.0.2.254\n",
		"etc/hosts": "192.0.2.11 web01\n"} // that an address has a name is no setting
	all := []inventory.ByHand{addr("192.0.2.11", "eth0"), addr("198.51.100.5", "bond0.7"), route("10.1.0.0/16", "192.0.2.252"), route("10.2.0.0/16", "192.0.2.253"),
		route("10.3.0.0/16", "198.51.100.1"), route("203.0.113.9", "192.0.2.252")}
	for _, c := range []struct {
		name          string
		files         map[string]string
		addrs, routes string
		want          []inventory.ByHand
	}{
		{"nobody wrote them down", nil, fixed, routes, all},
		{"written down in the ways of several systems", map[string]string{
			"etc/keepalived/keepalived.conf":                 "virtual_ipaddress {\n 192.0.2.11/24 dev eth0\n}\n",
			"etc/netplan/50-cloud-init.yaml":                 "addresses:\n- \"198.51.100.5/24\"\nroutes:\n- to: 10.1/16\n  via: 192.0.2.254\n",
			"etc/NetworkManager/system-connections/x.nmconn": "route1=10.2.0.0/16,192.0.2.253\n",
			"etc/rc.local": "#!/bin/sh\n/opt/net/routes.sh start\n", "opt/net/routes.sh": "ip route add 10.3.0.0/16 via 198.51.100.1\n",
			"etc/systemd/system/vpn.service": "ExecStart=/sbin/ip route add 203.0.113.9 via 192.0.2.254\n"}, fixed, routes, nil},
		{"one is written down with a mask of its own", map[string]string{"etc/sysconfig/network-scripts/route-eth0": "ADDRESS0=10.1.0.0\nNETMASK0=255.255.0.0\n"}, fixed, "10.1.0.0/16 via 192.0.2.252 dev eth0", all[:2]},
		{"the router was changed, and the settings have the old one", nil, fixed, "default via 192.0.2.1 dev eth0",
			append(all[:2:2], inventory.ByHand{What: "default gateway 192.0.2.1, set by hand", Fix: "write it into the network settings"})},
		{"a node of containers", map[string]string{"etc/cni/net.d/10-flannel.conflist": "{}"}, fixed, routes, all[:2]},
		{"Oracle on one server", map[string]string{"etc/oracle/ocr.loc": "local_only=TRUE\n"}, fixed, routes, all},
		{"a node of an Oracle cluster", map[string]string{"etc/oracle/ocr.loc": "ocrconfig_loc=+DATA\nlocal_only=FALSE\n"}, fixed, routes, nil},
		{"a card with a lease: its routes can be the DHCP server's", nil, line("eth0", "192.0.2.10/24", "dynamic ") + "\n" + line("eth0", "192.0.2.11/24", ""), routes,
			[]inventory.ByHand{addr("192.0.2.11", "eth0"), route("10.3.0.0/16", "198.51.100.1")}},
		{"a VPN has set the route to its own server", nil, line("eth0", "192.0.2.10/24", "") + "\n" + line("tun0", "10.8.0.6/24", ""), routes, all[2:5]},
		{"this system keeps its settings where nobody looks", map[string]string{"etc/sysconfig/network-scripts/ifcfg-eth0": ""}, fixed, routes, nil},
		{"a node of a cluster", map[string]string{"etc/corosync/corosync.conf": "totem {}"}, fixed, routes, nil},
		{"\"ip\" is not there", nil, "", "", nil},
	} {
		p := procTree{t, t.TempDir()}
		for _, card := range []string{"eth0", "eth1"} {
			os.MkdirAll(filepath.Join(p.root, "sys/class/net", card, "device"), 0o755)
		}
		p.file("sys/class/net/bond0/bonding/slaves", "eth1\n")
		p.file("sys/class/net/bond0.7/uevent", "DEVTYPE=vlan\n")
		os.Symlink("../bond0", filepath.Join(p.root, "sys/class/net/bond0.7/lower_bond0"))
		p.file("sys/class/net/docker0/uevent", "DEVTYPE=bridge\n")
		p.file("sys/class/net/tun0/uevent", "INTERFACE=tun0\n")
		p.file("usr/local/bin/tool", "\x00192.0.2.11 10.1.0.0/16") // a program
		for name, text := range base {
			p.file(name, text)
		}
		for name, text := range c.files {
			p.file(name, text)
		}
		if got := netByHand(p.root, c.addrs, c.routes, []inventory.NIC{{Name: "eth0", Gateway: "192.0.2.254"}, {Name: "eth1"}}); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got  %+v\n want %+v", c.name, got, c.want)
		}
	}
}

// What "route add" without -p set on a Windows, of what "route" and PowerShell keep and of
// what is no person's.
func TestRoutesSetByHandOnWindows(t *testing.T) {
	r := func(to, via, card string) winRoute {
		_, n, err := net.ParseCIDR(to)
		if err != nil {
			t.Fatal(err)
		}
		return winRoute{to: *n, via: net.ParseIP(via).To4(), card: card}
	}
	active := []winRoute{r("0.0.0.0/0", "192.0.2.254", "{A}"), r("10.1.0.0/16", "192.0.2.253", "{A}"), r("10.2.0.0/16", "192.0.2.253", "{A}"), r("10.7.0.0/16", "192.0.2.254", "{A}"), r("10.8.0.0/24", "10.8.0.1", "{TAP}"),
		r("203.0.113.9/32", "192.0.2.253", "{A}"), r("10.5.0.0/16", "0.0.0.0", "{A}"), r("224.0.0.0/4", "192.0.2.1", "{A}")}
	cards := map[string]bool{"{a}": true}
	netsh := "\r\nPublish  Type      Met  Prefix                    Idx  Gateway/Interface Name\r\n-------  --------  ---  ------------------------  ---  ------------------------\r\n" +
		"Yes      Other     1    10.1.0.0/16                 0  192.0.2.254\r\n"
	asked := 0
	say := func(text string, ok bool) func() (string, bool) {
		return func() (string, bool) { asked++; return text, ok }
	}
	want := []inventory.ByHand{{What: "route to 10.2.0.0/16 through 192.0.2.253, set by hand", Fix: "route -p add 10.2.0.0 mask 255.255.0.0 192.0.2.253"}}
	if got := routesByHand(active, cards, "192.0.2.254", say(netsh, true)); !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	if got := routesByHand(active, cards, "192.0.2.254", say("", true)); len(got) != 2 { // Windows keeps none, and prints nothing
		t.Errorf("%+v", got)
	}
	if got := routesByHand(active, cards, "192.0.2.254", say("", false)); got != nil {
		t.Errorf("Windows did not say what it keeps: %+v", got)
	}
	if asked != 3 {
		t.Errorf("netsh was run %d times", asked)
	}
	if got := routesByHand(active[:1], cards, "192.0.2.254", say("", true)); got != nil || asked != 3 {
		t.Errorf("nothing to look for, and netsh was run: %+v", got)
	}
}

func TestTheRouterOfAMachine(t *testing.T) {
	for want, nics := range map[string][]inventory.NIC{
		"192.0.2.254": {{Gateway: "192.0.2.254"}, {}, {Gateway: "192.0.2.254"}},
		"":            {{Gateway: "192.0.2.254"}, {Gateway: "198.51.100.1"}},
	} {
		if got := theRouter(nics); got != want {
			t.Errorf("%+v: %q", nics, got)
		}
	}
}
