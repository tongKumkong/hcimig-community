package hyperv

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// A virtual switch has a name and nothing else on Hyper-V: which VLANs a card gets is said
// on the card's own port, and so is whether other MAC addresses than its own pass.
func TestWhatACardIsGiven(t *testing.T) {
	f := newFake(t, 1, "Running")
	c, _ := client(f, &opener{})
	card := func(more map[string]interface{}) *inventory.Carries {
		n := map[string]interface{}{"name": "Network Adapter", "mac": "00155D0A0B0C", "switch": "vSwitch-LAN", "switch_type": "External", "vlan_mode": "Untagged",
			"vlan": 0, "vlan_native": 0, "vlan_list": "", "spoofing": "Off"}
		for k, v := range more {
			n[k] = v
		}
		f.vm["nics"] = []interface{}{n}
		m, err := c.Inventory(context.Background(), vmID)
		if err != nil {
			t.Fatal(err)
		}
		return m.NICs[0].Carries
	}
	for _, x := range []struct {
		what string
		card map[string]interface{}
		want inventory.Carries
	}{
		{"no VLAN set", nil, inventory.Carries{}},
		{"one VLAN", map[string]interface{}{"vlan_mode": "Access", "vlan": 20}, inventory.Carries{VLAN: 20}},
		{"a trunk", map[string]interface{}{"vlan_mode": "Trunk", "vlan_native": 1, "vlan_list": "10,100-319"}, inventory.Carries{VLAN: 1, Tagged: "10,100-319"}},
		{"a trunk without its list", map[string]interface{}{"vlan_mode": "Trunk"}, inventory.Carries{Tagged: inventory.SomeVLANs}},
		{"other MAC addresses", map[string]interface{}{"spoofing": "On"}, inventory.Carries{OtherMACs: true}},
		{"a private switch", map[string]interface{}{"switch_type": "Private"}, inventory.Carries{Inside: true}},
		{"an internal switch", map[string]interface{}{"switch_type": "Internal", "vlan_mode": "Access", "vlan": 7}, inventory.Carries{VLAN: 7, Inside: true}},
	} {
		if got := card(x.card); got == nil || *got != x.want {
			t.Errorf("%s: %+v, want %+v", x.what, got, x.want)
		}
	}
	// A private VLAN has a number that means nothing elsewhere, and a host that did not
	// answer the question said nothing.
	for _, mode := range []string{"Private", ""} {
		if got := card(map[string]interface{}{"vlan_mode": mode, "vlan": 20}); got != nil {
			t.Errorf("mode %q: %+v, want nothing said", mode, got)
		}
	}
}

// The list of a host's VMs names the networks of their cards as the inventory of each VM
// does, in the same order, so that they can be chosen for before a machine is added. A VM
// of which one card's network is not known by its name has none in the list.
func TestTheListNamesTheNetworks(t *testing.T) {
	f := newFake(t, 1, "Running")
	c, _ := client(f, &opener{})
	f.vm["nics"] = []interface{}{
		map[string]interface{}{"name": "Network Adapter", "mac": "00155D0A0B0C", "switch": "LAN", "switch_type": "External", "vlan_mode": "Access", "vlan": 20, "spoofing": "Off"},
		map[string]interface{}{"name": "Heartbeat", "mac": "00155D0A0B0D", "switch": "Inside", "switch_type": "Private", "vlan_mode": "Untagged", "spoofing": "Off"},
		map[string]interface{}{"name": "Spare", "mac": "00155D0A0B0E", "switch": "", "switch_type": "", "vlan_mode": "Untagged", "spoofing": "Off"}}
	m, err := c.Inventory(context.Background(), vmID)
	if err != nil {
		t.Fatal(err)
	}
	f.listRaw = `{"host":"HV01","os":"","vms":[{"id":"` + vmID + `","name":"erp-hv","state":"Running","nics":[
		{"switch":"LAN","switch_type":"External","vlan_mode":"Access","vlan":20,"vlan_native":0,"vlan_list":"","spoofing":"Off"},
		{"switch":"Inside","switch_type":"Private","vlan_mode":"Untagged","vlan":0,"vlan_native":0,"vlan_list":"","spoofing":"Off"},
		{"switch":"","switch_type":"","vlan_mode":"Untagged","vlan":0,"vlan_native":0,"vlan_list":"","spoofing":"Off"}]},
		{"id":"2","name":"one card without its VLAN","state":"Running","nics":[{"switch":"LAN","switch_type":"External","vlan_mode":"Untagged"},{"switch":"LAN","switch_type":"External","vlan_mode":""}]},
		{"id":"3","name":"no card","state":"Off","nics":[]},{"id":"4","name":"one card","state":"Off","nics":{"switch":"LAN","switch_type":"External","vlan_mode":"Trunk","vlan_native":1,"vlan_list":"10"}}]}`
	_, vms, err := c.ListVMs(context.Background())
	if err != nil || len(vms) != 4 {
		t.Fatalf("%v %+v", err, vms)
	}
	for i, n := range m.NICs {
		if vms[0].Networks[i] != n.Network || !reflect.DeepEqual(vms[0].Carries[i], n.Carries) {
			t.Errorf("card %d: %s %+v in the list, %s %+v in the inventory", i+1, vms[0].Networks[i], vms[0].Carries[i], n.Network, n.Carries)
		}
	}
	if got := strings.Join(vms[0].Networks, "|"); got != "LAN (VLAN 20)|Inside|not connected" || !vms[0].Carries[1].Inside {
		t.Errorf("%s, %+v", got, vms[0].Carries[1])
	}
	for i, want := range []string{"no card: ", "one card: LAN (trunk)", "one card without its VLAN: "} { // by name
		if v := vms[i+1]; v.Name+": "+strings.Join(v.Networks, "|") != want || len(v.Carries) != len(v.Networks) {
			t.Errorf("%s: %v %v, want %s", v.Name, v.Networks, v.Carries, want)
		}
	}
	// Asked once for all VMs, not in the loop over them.
	if s := scriptList(); strings.Count(s, "(Get-VMNetworkAdapter ") != 1 || !strings.Contains(s, "Get-VMNetworkAdapter -VM $vms ") {
		t.Errorf("the networks are asked for otherwise:\n%s", s)
	}
}
