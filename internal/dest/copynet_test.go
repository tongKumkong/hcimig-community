package dest

import (
	"reflect"
	"strings"
	"testing"
)

func TestReadCopyNet(t *testing.T) {
	read := func(n, r, gw string) (*CopyNet, error) {
		return ReadCopyNet(map[string]string{"network": "Production", "copy_network": n, "copy_range": r, "copy_gateway": gw})
	}
	if n, err := read("", "", ""); n != nil || err != nil {
		t.Errorf("none is set: %+v %v", n, err)
	}
	n, err := read(" Edge/Copies ", "", "")
	if err != nil || n.Network != "Edge/Copies" || n.Range != nil || n.Slot() != nil {
		t.Errorf("a network with DHCP: %+v %v", n, err)
	}
	n, err = read("Edge/Copies", "198.51.100.200-220/24", " 198.51.100.1 ")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := n.Slot(), map[string]string{"net_range": "198.51.100.200-198.51.100.220/24", "net_gw": "198.51.100.1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("what the image is told: %v, want %v", got, want)
	}
	n, err = read("Edge/Copies", "198.51.100.200-220/24", "")
	if err != nil || !reflect.DeepEqual(n.Slot(), map[string]string{"net_range": "198.51.100.200-198.51.100.220/24"}) {
		t.Errorf("no gateway: %+v %v", n, err)
	}
	for _, c := range []struct{ net, rng, gw, want string }{
		{"", "198.51.100.200-220/24", "", "choose that network too"},
		{"", "", "198.51.100.1", "choose that network too"},
		{"Edge/Copies", "198.51.100.200", "", "such as"},
		{"Edge/Copies", "", "198.51.100.1", "such as"}, // a gateway alone gives nobody an address
		{"Edge/Copies", "198.51.100.200-220/24", "198.51.101.1", "198.51.101.1 is not in the network of 198.51.100.200/24"},
		{"Edge/Copies", "198.51.100.200-220/24", "router", "is not an IPv4 address"},
	} {
		if n, err := read(c.net, c.rng, c.gw); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %+v %v", c, n, err)
		}
	}
}

func TestAllMACs(t *testing.T) {
	vm := &VM{MACs: []string{"fe:fc:fe:00:00:01"}}
	if got := vm.AllMACs(); !reflect.DeepEqual(got, vm.MACs) {
		t.Errorf("%v", got)
	}
	vm.CopyMAC, vm.MACs = "fe:fc:fe:00:00:02", append(make([]string, 0, 4), vm.MACs...)
	if got := vm.AllMACs(); len(got) != 2 || got[1] != vm.CopyMAC || len(vm.MACs) != 1 || vm.MACs[:2][1] != "" {
		t.Errorf("%v, the final cards %v", got, vm.MACs[:2])
	}
}
