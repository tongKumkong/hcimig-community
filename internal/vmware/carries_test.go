package vmware

import (
	"fmt"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// hostNet gives a host its port groups, each "name|vlan|switch|MAC switches that are on",
// and its switches, each "name|a network card of the host, or nothing".
func (f *fakeVC) hostNet(host string, groups, switches []string) {
	var g, s strings.Builder
	for _, x := range groups {
		w := strings.Split(x, "|")
		sec := ""
		for _, k := range []string{"allowPromiscuous", "macChanges", "forgedTransmits"} {
			sec += fmt.Sprintf("<%s>%v</%s>", k, strings.Contains(w[3], k), k)
		}
		fmt.Fprintf(&g, `<HostPortGroup xsi:type="HostPortGroup"><key>key-vim.host.PortGroup-%s</key><vswitch>key-vim.host.VirtualSwitch-%s</vswitch><computedPolicy><security>%s</security></computedPolicy><spec><name>%s</name><vlanId>%s</vlanId><vswitchName>%s</vswitchName><policy><security></security></policy></spec></HostPortGroup>`,
			w[0], w[2], sec, w[0], w[1], w[2])
	}
	for _, x := range switches {
		name, nic, _ := strings.Cut(x, "|")
		if nic != "" {
			nic = "<pnic>key-vim.host.PhysicalNic-" + nic + "</pnic>"
		}
		fmt.Fprintf(&s, `<HostVirtualSwitch xsi:type="HostVirtualSwitch"><name>%s</name><key>key-vim.host.VirtualSwitch-%s</key><numPorts>128</numPorts>%s</HostVirtualSwitch>`, name, name, nic)
	}
	f.set(host, "config.network.portgroup", val("ArrayOfHostPortGroup", g.String()))
	f.set(host, "config.network.vswitch", val("ArrayOfHostVirtualSwitch", s.String()))
}

func portSetting(vlan, more string) string {
	return val("VMwareDVSPortSetting", "<blocked><inherited>false</inherited><value>false</value></blocked>"+vlan+more)
}

func vlanID(n int) string {
	return fmt.Sprintf(`<vlan xsi:type="VmwareDistributedVirtualSwitchVlanIdSpec"><inherited>false</inherited><vlanId>%d</vlanId></vlan>`, n)
}

func trunkOf(ranges ...int) string {
	s := `<vlan xsi:type="VmwareDistributedVirtualSwitchTrunkVlanSpec"><inherited>false</inherited>`
	for i := 0; i+1 < len(ranges); i += 2 {
		s += fmt.Sprintf("<vlanId><start>%d</start><end>%d</end></vlanId>", ranges[i], ranges[i+1])
	}
	return s + "</vlan>"
}

func portCard(key int, group string) string {
	return fmt.Sprintf(`<%%s xsi:type="VirtualVmxnet3"><key>%d</key><backing xsi:type="VirtualEthernetCardDistributedVirtualPortBackingInfo"><port><portgroupKey>%s</portgroupKey></port></backing><macAddress>00:50:56:aa:01:%02x</macAddress></%%s>`, key, group, key%256)
}

func nameCard(key int, name string) string {
	return fmt.Sprintf(`<%%s xsi:type="VirtualVmxnet3"><key>%d</key><backing xsi:type="VirtualEthernetCardNetworkBackingInfo"><deviceName>%s</deviceName></backing><macAddress>00:50:56:aa:02:%02x</macAddress></%%s>`, key, name, key%256)
}

func said(l []*inventory.Carries) string {
	var out []string
	for _, k := range l {
		if k == nil {
			out = append(out, "?")
			continue
		}
		out = append(out, strings.Trim(fmt.Sprintf("%+v", *k), "{}"))
	}
	return strings.Join(out, " / ")
}

// A network on VMware was a name. What it hands to a card (one VLAN or many with their
// numbers, other MAC addresses, a way off the host) is read with the list, once for each
// network.
func TestWhatANetworkCarriesIsReadOnce(t *testing.T) {
	f := newFake(t)
	f.objs["host-10"] = fakeObj{"HostSystem", "esx02.example", "domain-c8", ""}
	f.objs["host-20"] = fakeObj{"HostSystem", "solo.example", "domain-s20", ""}
	f.objs["domain-s20"] = fakeObj{"ComputeResource", "solo.example", "group-h4", ""}
	on := func(host string) map[string]string {
		return map[string]string{"runtime.host": moVal("HostSystem", host)}
	}
	all := "allowPromiscuous macChanges forgedTransmits"
	f.addVM(&fakeVM{id: "vm-1", name: "router", power: "poweredOn", nics: nameCard(4000, "Trunk") + portCard(4001, "dvportgroup-7")})
	f.addVM(&fakeVM{id: "vm-2", name: "web", power: "poweredOn", more: on("host-10"), nics: nameCard(4000, "Trunk") + nameCard(4001, "Inside") + nameCard(4002, "Gone")})
	f.addVM(&fakeVM{id: "vm-3", name: "solo", power: "poweredOff", more: on("host-20"), nics: nameCard(4000, "Trunk") + portCard(4001, "dvportgroup-8")})
	f.addVM(&fakeVM{id: "vm-4", name: "guest", power: "poweredOn", nics: portCard(4000, "dvportgroup-9") + portCard(4001, "dvportgroup-10") + portCard(4002, "dvportgroup-7")})
	f.hostNet("host-9", []string{"Trunk|4095|vSwitch0|" + all, "Servers|110|vSwitch0|macChanges forgedTransmits"}, []string{"vSwitch0|vmnic0"})
	f.hostNet("host-10", []string{"Trunk|4095|vSwitch0|" + all, "Inside|0|vSwitch1|"}, []string{"vSwitch0|vmnic0", "vSwitch1"})
	f.hostNet("host-20", []string{"Trunk|20|vSwitch0|macChanges forgedTransmits"}, []string{"vSwitch0|vmnic0"})
	f.set("dvportgroup-7", "config.defaultPortConfig", portSetting(vlanID(110), `<securityPolicy><allowPromiscuous><inherited>false</inherited><value>true</value></allowPromiscuous><forgedTransmits><inherited>false</inherited><value>true</value></forgedTransmits></securityPolicy>`))
	f.set("dvportgroup-8", "config.defaultPortConfig", portSetting(trunkOf(0, 4094), ""))
	f.set("dvportgroup-9", "config.defaultPortConfig", portSetting(trunkOf(100, 319, 10, 10), `<macManagementPolicy><inherited>false</inherited><allowPromiscuous>false</allowPromiscuous><forgedTransmits>true</forgedTransmits><macLearningPolicy><inherited>false</inherited><enabled>true</enabled></macLearningPolicy></macManagementPolicy>`))
	f.set("dvportgroup-10", "config.defaultPortConfig", portSetting(`<vlan xsi:type="VmwareDistributedVirtualSwitchPvlanSpec"><inherited>false</inherited><pvlanId>201</pvlanId></vlan>`, ""))
	c := connect(t, f)
	vms, err := c.ListVMs()
	if err != nil {
		t.Fatal(err)
	}
	before := f.count("RetrievePropertiesEx")
	c.ReadCarries(vms)
	// One question for the distributed port groups, one for the hosts.
	if n := f.count("RetrievePropertiesEx") - before; n != 2 {
		t.Errorf("%d questions for %d VMs", n, len(vms))
	}
	want := map[string]string{
		"router": "VLAN:0 Tagged:all OtherMACs:true Inside:false / VLAN:110 Tagged: OtherMACs:true Inside:false",
		"web":    "VLAN:0 Tagged:all OtherMACs:true Inside:false / VLAN:0 Tagged: OtherMACs:false Inside:true / ?",
		"solo":   "VLAN:20 Tagged: OtherMACs:false Inside:false / VLAN:0 Tagged:all OtherMACs:false Inside:false",
		"guest":  "VLAN:0 Tagged:10,100-319 OtherMACs:true Inside:false / ? / VLAN:110 Tagged: OtherMACs:true Inside:false",
	}
	for _, v := range vms {
		if len(v.Carries) != len(v.Networks) || said(v.Carries) != want[v.Name] {
			t.Errorf("%s, on %v:\n got %s\nwant %s", v.Name, v.Networks, said(v.Carries), want[v.Name])
		}
	}
}

// A host that is cut off says nothing of itself: another one of its cluster is asked. A
// server that refuses the question leaves the list as it is.
func TestWhatANetworkCarriesFromAnotherHost(t *testing.T) {
	f := newFake(t)
	f.objs["host-10"] = fakeObj{"HostSystem", "esx02.example", "domain-c8", ""}
	f.addVM(&fakeVM{id: "vm-1", name: "a", power: "poweredOn", more: map[string]string{"runtime.host": moVal("HostSystem", "host-10")}, nics: nameCard(4000, "Servers")})
	f.addVM(&fakeVM{id: "vm-2", name: "b", power: "poweredOn", nics: nameCard(4000, "Servers")})
	f.hostNet("host-9", []string{"Servers|110|vSwitch0|"}, []string{"vSwitch0|vmnic0"})
	c := connect(t, f)
	vms, err := c.ListVMs()
	if err != nil {
		t.Fatal(err)
	}
	c.ReadCarries(vms)
	for _, v := range vms {
		if said(v.Carries) != "VLAN:110 Tagged: OtherMACs:false Inside:false" {
			t.Errorf("%s: %s", v.Name, said(v.Carries))
		}
	}
	f.onCall = func(method string, nth int) string {
		if method == "RetrievePropertiesEx" {
			return "InvalidProperty"
		}
		return ""
	}
	for i := range vms {
		vms[i].Carries = nil
	}
	c.ReadCarries(vms)
	if vms[0].Carries != nil || vms[0].Networks[0] != "Servers" {
		t.Errorf("after a refused question: %+v", vms[0])
	}
}
