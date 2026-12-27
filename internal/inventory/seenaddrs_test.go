package inventory

import (
	"strings"
	"testing"
)

func TestSeenAddrs(t *testing.T) {
	got := SeenAddrs("192.0.2.10", "", " 192.0.2.11 ", "fe80::1", "169.254.3.4", "0.0.0.0", "::1", "2001:DB8::1", "not an address", "192.0.2.12/24")
	if strings.Join(got, " ") != "192.0.2.10 192.0.2.11 2001:db8::1" {
		t.Fatalf("got %v", got)
	}
	if SeenAddrs() != nil || SeenAddrs("fe80::1") != nil {
		t.Fatal("nothing seen: no list")
	}
}
