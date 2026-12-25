package source

import (
	"net"
	"testing"
)

// The cards of the machine the test runs on, asked for real: every one has
// an address, and asking a card that is not there says nothing.
func TestCardsOfThisMachine(t *testing.T) {
	nics, _, _ := localNICs()
	for _, n := range nics {
		if _, err := net.ParseMAC(n.MAC); err != nil {
			t.Errorf("%+v: %v", n, err)
		}
		if m := permMAC(n.Name); m != "" {
			if _, err := net.ParseMAC(m); err != nil {
				t.Errorf("%s: built-in address %q", n.Name, m)
			}
		}
	}
	if m := permMAC("hcimig-none0"); m != "" {
		t.Errorf("a card that is not there: %q", m)
	}
}
