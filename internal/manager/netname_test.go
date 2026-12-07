package manager

import (
	"testing"

	"hcimig/internal/scp"
)

// A tenant's network is found by the names people type: the label an error
// lists (with or without its bracket), "vpc/subnet", "vpc:subnet", in any
// spacing and case, the subnet's name alone when it is the only one, and
// SCP's ids. Seen from a real SCP: the label without its bracket and the
// documented "vpc:subnet" form were refused.
func TestFindNetworkByTheNamesPeopleType(t *testing.T) {
	nets := []scp.Network{
		{Kind: "vpc", VPCID: "v1", VPCName: "demo-vpc", SubnetID: "s-app", SubnetName: "app-subnet", CIDR: "192.168.50.0/24"},
		{Kind: "vpc", VPCID: "v1", VPCName: "demo-vpc", SubnetID: "s-1", SubnetName: "Subnet 1 ", CIDR: "192.168.0.0/24"},
		{Kind: "vpc", VPCID: "v2", VPCName: "other-vpc", SubnetID: "s-2", SubnetName: "Subnet 1", CIDR: "10.9.0.0/24"},
		{Kind: "classic", SwitchID: "sw1", SwitchName: "LAN-A"},
		{Kind: "edge", SwitchID: "e1", SwitchName: "Edge1", PortID: "p40", PortName: "VLAN40", VLAN: "40"},
	}
	for want, id := range map[string]string{
		"demo-vpc:app-subnet":                     "s-app",
		"demo-vpc / app-subnet":                   "s-app",
		"demo-vpc / app-subnet (192.168.50.0/24)": "s-app",
		"Demo-VPC/App-Subnet":                     "s-app",
		"app-subnet":                              "s-app",
		"vpc:s-app":                               "s-app",
		"s-app":                                   "s-app",
		"demo-vpc / Subnet 1  (192.168.0.0/24)":   "s-1", // as an older list printed it
		"demo-vpc / Subnet 1 (192.168.0.0/24)":    "s-1",
		"other-vpc:subnet 1":                      "s-2",
		"LAN-A":                                   "sw1",
		"lan-a (classic)":                         "sw1",
		"Edge1 / VLAN40":                          "p40",
		"Edge1/VLAN40 (edge, VLAN 40)":            "p40",
		"edge:p40":                                "p40",
	} {
		n, ok := findNetwork(nets, want)
		got := n.SubnetID + n.PortID
		if n.Kind == "classic" {
			got = n.SwitchID
		}
		if !ok || got != id {
			t.Errorf("%q: found %v %q, want %q", want, ok, got, id)
		}
	}
	// A name two networks share fits none (the error lists them); a name
	// that is not there is not found.
	for _, want := range []string{"Subnet 1", "demo-vpc / nothing", "app", ""} {
		if n, ok := findNetwork(nets, want); ok {
			t.Errorf("%q found %+v", want, n)
		}
	}
	if l := nets[1].Label(); l != "demo-vpc / Subnet 1 (192.168.0.0/24)" {
		t.Errorf("label %q", l)
	}
}
