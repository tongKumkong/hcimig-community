package sockets

import (
	"net/netip"
	"testing"
)

// A source that leaves its network closes what its own programs had opened to other
// machines: not its users' connections, not those within it, and none of its storage.
func TestWhatAMachineClosesBeforeItLeaves(t *testing.T) {
	open := map[int]bool{443: true, 1433: true}
	own := map[netip.Addr]bool{netip.MustParseAddr("192.0.2.20"): true, netip.MustParseAddr("198.51.100.20"): true, netip.MustParseAddr("2001:db8::20"): true,
		netip.MustParseAddr("127.0.0.1"): true, netip.MustParseAddr("::1"): true}
	for _, c := range []struct {
		what     string
		own, far string
		state    State
		want     bool
	}{
		{"a gateway for meters", "192.0.2.20:51000", "192.0.2.61:502", Up, true},
		{"a database elsewhere", "[2001:db8::20]:51001", "[2001:db8::9]:5432", Up, true},
		{"a user of its database", "192.0.2.20:1433", "192.0.2.77:50100", Up, false},
		{"its own database, by its address", "192.0.2.20:51002", "192.0.2.20:1433", Up, false},
		{"its own database, by its other address", "192.0.2.20:51003", "198.51.100.20:1433", Up, false},
		{"within the machine", "127.0.0.1:51004", "127.0.0.1:8080", Up, false},
		{"a file server", "192.0.2.20:51005", "192.0.2.5:445", Up, false},
		{"a disk", "192.0.2.20:51006", "192.0.2.6:3260", Up, false},
		{"no answer yet", "192.0.2.20:51007", "192.0.2.62:502", Trying, false},
		{"over already", "192.0.2.20:51008", "192.0.2.63:502", Over, false},
	} {
		if got := called(Conn{Own: netip.MustParseAddrPort(c.own), Far: netip.MustParseAddrPort(c.far), State: c.state}, open, own); got != c.want {
			t.Errorf("%s: closed %v, want %v", c.what, got, c.want)
		}
	}
	// (Tried with the ss and the kernels of Ubuntu 18.04, AlmaLinux 8 and 9, Debian 12 and openSUSE 15.)
	const want = "( dport != :139 and dport != :2049 and dport != :3260 and dport != :4420 and dport != :445 and sport != :1433 and sport != :443 and not dst 127.0.0.0/8 and not dst [::1]" +
		" and not dst 192.0.2.20 and not dst 198.51.100.20 and not dst [2001:db8::20] )"
	if got := ssFilter(open, own); got != want {
		t.Errorf("for ss:\n%s\nwant\n%s", got, want)
	}
}
