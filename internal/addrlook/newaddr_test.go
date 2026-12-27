package addrlook

import (
	"fmt"
	"testing"
)

func TestNewAddrs(t *testing.T) {
	set, not := NewAddrs("[finalize] RESULT addrs=198.51.100.20\n[finalize] RESULT new-addrs=192.0.2.10=198.51.100.20 -=203.0.113.5 bad 192.0.2.1=x\n")
	if fmt.Sprint(set) != "[{192.0.2.10 198.51.100.20} { 203.0.113.5}]" || not != "" {
		t.Fatalf("%v %q", set, not)
	}
	// The adaptation ran twice: the last word counts.
	set, not = NewAddrs("RESULT new-addrs=192.0.2.10=198.51.100.20\nRESULT new-addrs=not-set /etc/a: the address stands in it 2 times\n")
	if len(set) != 0 || not != "/etc/a: the address stands in it 2 times" {
		t.Fatalf("%v %q", set, not)
	}
	if set, not = NewAddrs("RESULT addrs=192.0.2.10"); len(set) != 0 || not != "" {
		t.Fatalf("nothing was chosen: %v %q", set, not)
	}
}

// The new VM is on another network: the source, still on, may well answer at its old
// address where both networks are one wire. That is no conflict.
func TestRenew(t *testing.T) {
	for _, c := range []struct{ what, items, log, want string }{
		{"nothing chosen", "192.0.2.10#0 192.0.2.11", "RESULT addrs=192.0.2.10", "192.0.2.10#0 192.0.2.11"},
		{"not set", "192.0.2.10#0", "RESULT new-addrs=not-set why", "192.0.2.10#0"},
		{"the card's further addresses go with it, another card keeps its own", "192.0.2.10#0 192.0.2.11#0 10.20.0.5#1", "RESULT new-addrs=192.0.2.10=198.51.100.20", "198.51.100.20#0 10.20.0.5#1"},
		{"the same network: a further address that the copied system still has is looked for", "192.0.2.10#0 192.0.2.11#0 192.0.2.12#0", "RESULT new-addrs=192.0.2.10=192.0.2.30\n[finalize] RESULT addrs=192.0.2.30 192.0.2.11", "192.0.2.30#0 192.0.2.11#0"},
		{"read through the platform: no card is known", "192.0.2.10 10.20.0.5", "RESULT new-addrs=192.0.2.10=198.51.100.20", "198.51.100.20 10.20.0.5"},
		{"the old one is not known", "10.20.0.5#1", "RESULT new-addrs=-=198.51.100.20", "198.51.100.20 10.20.0.5#1"},
		{"a card gets what another one had", "192.0.2.10#0 192.0.2.20#1", "RESULT new-addrs=192.0.2.10=192.0.2.20 192.0.2.20=192.0.2.30", "192.0.2.20#0 192.0.2.30#1"},
		{"the adaptation named the new one already", "198.51.100.20", "RESULT new-addrs=192.0.2.10=198.51.100.20", "198.51.100.20"},
	} {
		if got := FormatItems(Renew(ParseItems(c.items), c.log)); got != c.want {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
}
