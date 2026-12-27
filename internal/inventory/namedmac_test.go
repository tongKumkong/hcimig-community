package inventory

import (
	"fmt"
	"reflect"
	"testing"
)

func TestMACsIn(t *testing.T) {
	for text, want := range map[string][]string{
		"interfaces {\n  ethernet eth0 {\n    hw-id 00:50:56:00:00:0A\n    address 192.0.2.1/24\n  }\n  ethernet eth1 {\n    hw-id \"00:50:56:00:00:0b\"": {"00:50:56:00:00:0a", "00:50:56:00:00:0b"},
		"mac-address 0050.5600.000a.":            {"00:50:56:00:00:0a"},
		"HWADDR=00-50-56-00-00-0A,mac-static":    {"00:50:56:00:00:0a"},
		"eth0-00:50:56:00:00:0a (up)":            {"00:50:56:00:00:0a"},
		"client-id 1:00:50:56:00:00:0a":          nil, // a DHCP client's id
		"MD5 aa:bb:cc:dd:ee:f0:00:11:22:33:44":   nil, // a fingerprint
		"2001:db8:12:34:56:78:9a:bc":             nil,
		"serial x00:50:56:00:00:0a":              nil,
		"00:50:56:00:00:0a7":                     nil,
		"ff:ff:ff:ff:ff:ff 00:00:00:00:00:00":    nil,
		"01:00:5e:00:00:05 33:33:00:00:00:01":    nil, // groups
		"0050.5600.000a.1 and 1.0050.5600.000a ": nil,
		"2026-12-26-10-11-12 and 12:30:45":       nil,
		"no address":                             nil, "": nil,
	} {
		if got := MACsIn(text); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

func TestCleanNamedMACs(t *testing.T) {
	many := []NamedMAC{{"00-50-56-00-00-0A", " config.boot\x00"}, {"00:50:56:00:00:0a", "again"}, {"", "x"}, {"00:50:56:00:00:0b", ""}, {"rm -rf", "x"}}
	if got := CleanNamedMACs(many); !reflect.DeepEqual(got, []NamedMAC{{"00:50:56:00:00:0a", "config.boot"}}) {
		t.Errorf("%+v", got)
	}
	for i := 0; i < 100; i++ {
		many = append(many, NamedMAC{fmt.Sprintf("00:50:56:00:01:%02x", i), "leases"})
	}
	if n := len(CleanNamedMACs(many)); n != maxNamedMACs {
		t.Errorf("%d kept", n)
	}
}
