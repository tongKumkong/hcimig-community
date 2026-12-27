package main

import (
	"net"
	"strings"
	"testing"

	"hcimig/internal/source"
)

// What the boot image says of its cards: an address with the length of its network for
// each, and the router only where it is in that network.
func TestLocalNets(t *testing.T) {
	nets := localNets()
	said := map[string]bool{}
	for _, n := range nets {
		ip, sub, err := net.ParseCIDR(n.Addr)
		if err != nil || len(n.MAC) != 17 {
			t.Fatalf("%+v: %v", n, err)
		}
		said[ip.String()] = true
		if n.GW != "" && !sub.Contains(net.ParseIP(n.GW)) {
			t.Errorf("%+v: the router is not in that network", n)
		}
	}
	routers := source.DefaultRouters()
	cards, _ := net.Interfaces()
	for _, c := range cards {
		addrs, _ := c.Addrs()
		for _, a := range addrs {
			ip := strings.Split(a.String(), "/")[0]
			if len(c.HardwareAddr) == 6 && net.ParseIP(ip).To4() != nil && len(addrs) == 1 && !said[ip] {
				t.Errorf("%s of %s is missing (routers %v) in %+v", ip, c.Name, routers, nets)
			}
		}
	}
	if len(localIPs()) > 0 && len(nets) == 0 {
		t.Error("this machine has addresses, and no card is named")
	}
}
