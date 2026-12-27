package source

import (
	"net"
	"os/exec"
	"strings"
	"testing"
)

// On a real Windows, as an administrator (go test -c, and started there): a route that
// "route add" sets is named while Windows does not keep it, and no longer with -p.
func TestARouteSetByHandOnThisWindows(t *testing.T) {
	nics, _, _ := localNICs()
	via := ""
	for i := range nics {
		nics[i].DHCP = "" // (as with an address of its own)
		if g := net.ParseIP(nics[i].Gateway).To4(); via == "" && nics[i].Left == "" && g != nil {
			via = net.IPv4(g[0], g[1], g[2], g[3]^2).String() // another one than the router: that changes nothing
		}
	}
	if via == "" {
		t.Skip("no network card with a router here")
	}
	named := func() (n int) {
		for _, h := range localNetByHand(nics) {
			t.Logf("%+v", h)
			if strings.HasPrefix(h.What, "route to 203.0.113.0/24 through "+via+",") && h.Fix == "route -p add 203.0.113.0 mask 255.255.255.0 "+via {
				n++
			}
		}
		return n
	}
	route := func(args ...string) { exec.Command("route", args...).Run() }
	if named() != 0 {
		t.Skip("this route is there already")
	}
	defer route("delete", "203.0.113.0")
	route("add", "203.0.113.0", "mask", "255.255.255.0", via)
	if n := named(); n != 1 {
		t.Errorf("set by hand: named %d times", n)
	}
	route("-p", "add", "203.0.113.0", "mask", "255.255.255.0", via)
	if n := named(); n != 0 {
		t.Errorf("Windows keeps it now: named %d times", n)
	}
}
