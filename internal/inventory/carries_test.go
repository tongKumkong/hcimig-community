package inventory

import "testing"

func TestVLANLists(t *testing.T) {
	for _, c := range []struct {
		in   [][2]int
		want string
	}{
		{nil, ""},
		{[][2]int{{110, 110}}, "110"},
		{[][2]int{{0, 4094}}, AllVLANs}, // as VMware writes "all" on a distributed port group
		{[][2]int{{1, 4095}}, AllVLANs},
		{[][2]int{{0, 0}}, ""}, // only what has no number
		{[][2]int{{300, 319}, {10, 10}, {100, 300}}, "10,100-319"},
		{[][2]int{{1, 2000}, {2001, 4094}}, AllVLANs},
	} {
		if got := VLANRanges(c.in); got != c.want {
			t.Errorf("%v: %q, not %q", c.in, got, c.want)
		}
	}
	if got := VLANList(12, 10, 11, 20, 20); got != "10-12,20" {
		t.Errorf("single ones: %q", got)
	}
	for _, c := range []struct {
		list string
		id   int
		want string
	}{{"10,100-319", 10, "100-319"}, {"10,100-319", 100, "10,101-319"}, {"10,100-319", 200, "10,100-199,201-319"}, {"20", 20, ""}, {"20", 0, "20"}, {"", 7, ""}} {
		if got := VLANsBut(c.list, c.id); got != c.want {
			t.Errorf("%q without %d: %q, not %q", c.list, c.id, got, c.want)
		}
	}
	for list, want := range map[string]string{"10,100-319": "10, 100-319", "all": "all", "1,3,5,7,9,11,13,15,17-20": "1, 3, 5, 7, 9, 11 +6"} {
		if got := VLANsText(list); got != want {
			t.Errorf("%q for a person: %q, not %q", list, got, want)
		}
	}
	for list, n := range map[string]int{"10,100-319": 221, "all": 4094, "": 0, "10 - 12 , 20": 4, "wide": 0} {
		if got := CountVLANs(list); got != n {
			t.Errorf("%q: %d VLANs, not %d", list, got, n)
		}
	}
}

// HCI writes the VLANs of a port group as a list, SCP as a text.
func TestPortGroupCarries(t *testing.T) {
	for _, c := range []struct {
		name, kind, vlans string
		native            int
		want              *Carries
	}{
		{"vlan100", "access", "100", 0, &Carries{VLAN: 100}},
		{"Trunk_All", "trunk", "all", 1, &Carries{VLAN: 1, Tagged: AllVLANs}},
		{"rooms", "trunk", "10, 100-319", 10, &Carries{VLAN: 10, Tagged: "10,100-319"}},
		{"rooms", "trunk", "", 0, &Carries{Tagged: SomeVLANs}}, // which ones is not told
		{"new", "access", "", 0, nil},
		{"new", "", "100", 0, nil},
		{"acmp-vpc-trunk-1", "trunk", "all", 1, nil}, // SCP's own
	} {
		if got := PortGroupCarries(c.name, c.kind, c.vlans, c.native); (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s, %s %q: %+v, not %+v", c.name, c.kind, c.vlans, got, c.want)
		}
	}
}

func TestWhatANetworkLetsThrough(t *testing.T) {
	trunk, part, plain := &Carries{Tagged: AllVLANs}, &Carries{VLAN: 1, Tagged: "10-20,30"}, &Carries{VLAN: 110}
	for _, c := range []struct {
		n    *Carries
		list string
		want bool
	}{
		{trunk, "10,100-319", true}, {trunk, AllVLANs, true},
		{part, "12-15,30", true}, {part, "10-30", false}, {part, AllVLANs, false},
		{plain, "110", false}, // its frames come without a number there
		{trunk, "", false}, {trunk, "x", false},
		{trunk, SomeVLANs, true}, {plain, SomeVLANs, false}, {&Carries{Tagged: SomeVLANs}, "10", true}, {&Carries{Tagged: SomeVLANs}, "", false},
	} {
		if got := c.n.Lets(c.list); got != c.want {
			t.Errorf("%+v lets %q through: %v", *c.n, c.list, got)
		}
	}
}
