package manager

import (
	"encoding/json"
	"reflect"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/scp"
)

// A server that others use and that has its address from DHCP may get another one with other
// MAC addresses. The same ones are proposed, only where that prevents it.
func TestTheAddressOfAServerFromDHCP(t *testing.T) {
	const ip = "192.0.2.10"
	files := inventory.Role{Kind: inventory.RoleFiles, State: inventory.RoleRunning}
	leased := func(place int) []inventory.NIC {
		nics := []inventory.NIC{{Name: "Ethernet0", MAC: "00:50:56:00:00:01", Addrs: []string{"198.51.100.7/24"}}, {Name: "Ethernet1", MAC: "00:50:56:00:00:02", Addrs: []string{ip + "/24"}, DHCP: ip}}
		return nics[place:]
	}
	want := &keepMACFor{Why: "dhcp", What: ip, Card: "Ethernet1", MAC: "00:50:56:00:00:02", By: "settings"}
	nets := []scp.Network{{Kind: "vpc", SubnetID: "sub-1", SubnetName: "app", VPCName: "one", CIDR: "198.51.100.0/24", DHCP: true}, {Kind: "classic", SwitchID: "sw-1", SwitchName: "old"}}
	into := func(c CardTarget) func(*Manager, *Job, *Node) {
		return func(m *Manager, j *Job, _ *Node) {
			m.scpc.mu.Lock()
			m.scpc.entry("scp-a").places = map[string]*scpPlace{placeKey("t1", "p1"): {Networks: nets}}
			m.scpc.mu.Unlock()
			j.Target = &Target{SCP: "scp-a", Tenant: "t1", Pool: "p1", Cards: []CardTarget{c}}
		}
	}
	newVM := func(ips ...string) func(*Manager, *Job, *Node) {
		return func(m *Manager, j *Job, _ *Node) {
			m.Nodes["vm"], j.Receiver = &Node{ID: "vm", IPs: ips}, "vm"
		}
	}
	// The network that the boot image found on each card of the new VM, "" for none yet.
	onNets := func(addrs ...string) func(*Manager, *Job, *Node) {
		return func(m *Manager, j *Job, _ *Node) {
			vm := &Node{ID: "vm"}
			j.VM = &dest.VM{ID: "1"}
			for i, a := range addrs {
				mac := "fe:fc:fe:00:00:0" + string(rune('1'+i))
				j.VM.MACs = append(j.VM.MACs, mac)
				if a != "" {
					vm.Nets, vm.IPs = append(vm.Nets, CardNet{MAC: mac, Addr: a}), append(vm.IPs, ipOf(a))
				}
			}
			m.Nodes["vm"], j.Receiver = vm, "vm"
		}
	}
	two := append(leased(1), leased(0)[0])
	half := leased(1)
	half[0].Addrs = []string{ip + "/25"}
	for name, c := range map[string]struct {
		mc     inventory.Machine
		usedBy int
		set    func(*Manager, *Job, *Node)
		want   *keepMACFor
	}{
		"used by others":                 {inventory.Machine{NICs: leased(1)}, 3, nil, want},
		"by its shared folders":          {inventory.Machine{NICs: leased(1), Roles: []inventory.Role{files}}, 0, nil, want},
		"by nobody":                      {inventory.Machine{NICs: leased(1)}, 0, nil, nil},
		"a fixed address":                {inventory.Machine{NICs: []inventory.NIC{{Name: "Ethernet0", MAC: "00:50:56:00:00:01", Addrs: []string{ip + "/24"}}}}, 3, nil, nil},
		"its main address is fixed":      {inventory.Machine{NICs: leased(0)}, 3, nil, nil},
		"started from the hcimig image":  {inventory.Machine{NICs: leased(1), BootImage: true}, 3, nil, nil},
		"no card for it":                 {inventory.Machine{NICs: append(leased(1), inventory.NIC{Name: "Ethernet2", MAC: "00:50:56:00:00:03"})}, 3, func(_ *Manager, j *Job, _ *Node) { j.CardsLeft = []string{leased(1)[0].Key()} }, nil},
		"the platform gives the address": {inventory.Machine{NICs: leased(1)}, 3, into(CardTarget{Network: netRef(nets[0])}), nil},
		"a switch of the same platform":  {inventory.Machine{NICs: leased(1)}, 3, into(CardTarget{Network: netRef(nets[1])}), want},
		"in the same network":            {inventory.Machine{NICs: leased(1)}, 3, newVM("203.0.113.9", "192.0.2.77"), want},
		"in another network":             {inventory.Machine{NICs: leased(1)}, 3, newVM("203.0.113.9"), nil},
		"its new VM has not said":        {inventory.Machine{NICs: leased(1)}, 3, newVM(), want},
		"its own card in another network, the other one in this":        {inventory.Machine{NICs: two}, 3, onNets("203.0.113.9/24", "192.0.2.77/24"), nil},
		"its own card in the same network, the other one not":           {inventory.Machine{NICs: two}, 3, onNets("192.0.2.77/24", "203.0.113.9/24"), want},
		"in the same network, which the source knows by another length": {inventory.Machine{NICs: half}, 3, onNets("192.0.2.200/24"), want},
		"through SCP, where it stays in another network": {inventory.Machine{NICs: leased(1)}, 3, func(m *Manager, j *Job, src *Node) {
			into(CardTarget{})(m, j, src)
			onNets("203.0.113.9/24")(m, j, src)
		}, nil},
		"through SCP, which moves it to another one afterwards": {inventory.Machine{NICs: leased(1)}, 3, func(m *Manager, j *Job, src *Node) {
			into(CardTarget{Network: netRef(nets[1])})(m, j, src)
			onNets("203.0.113.9/24")(m, j, src)
		}, want},
		"through SCP, started from an older image": {inventory.Machine{NICs: leased(1)}, 3, func(m *Manager, j *Job, src *Node) {
			into(CardTarget{Network: netRef(nets[1])})(m, j, src)
			newVM("203.0.113.9")(m, j, src)
		}, want},
		"its own card has no address yet": {inventory.Machine{NICs: two}, 3, onNets("", "203.0.113.9/24"), want},
		"a person gave it another":        {inventory.Machine{NICs: leased(1)}, 3, func(_ *Manager, j *Job, _ *Node) { j.NewAddrs = []CardAddress{{Address: "192.0.2.80/24"}} }, nil},
		"another for its other card only": {inventory.Machine{NICs: append(leased(1), leased(0)[0])}, 3, func(_ *Manager, j *Job, _ *Node) {
			j.NewAddrs = []CardAddress{{}, {Address: "198.51.100.80/24"}}
		}, want},
		"by hand": {inventory.Machine{NICs: leased(1)}, 3, func(m *Manager, j *Job, _ *Node) { m.Dests["d"].Driver = "manual"; j.VM = &dest.VM{ID: "1"} },
			&keepMACFor{Why: "dhcp", What: ip, Card: "Ethernet1", MAC: "00:50:56:00:00:02", By: "platform"}},
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := testManager(t)
			j, src := agentRig(t, m, c.mc, Job{})
			m.mu.Lock()
			defer m.mu.Unlock()
			src.UsedBy = c.usedBy
			if c.set != nil {
				c.set(m, j, src)
			}
			if got := m.keepMACOf(j); !reflect.DeepEqual(got, c.want) {
				t.Errorf("%+v, want %+v", got, c.want)
			}
		})
	}
}

// A wave names those for which one order settles it, each with its id.
func TestAddressesFromDHCPOfAWave(t *testing.T) {
	m, srv := testManager(t)
	ids := map[string]string{}
	for _, name := range []string{"pay", "files", "desk"} {
		j, n := restartWaitRig(t, m, "src-"+name, name)
		n.Machine.NICs[0].Addrs, n.Machine.NICs[0].DHCP = []string{"192.0.2.10/24"}, "192.0.2.10"
		if name != "desk" {
			n.UsedBy = 4
		}
		j.Wave, ids[name] = "w1", j.ID
	}
	m.mu.Lock()
	m.Waves = map[string]*Wave{"w1": {Name: "w1"}}
	m.mu.Unlock()
	get := func() *someJobs {
		var w struct{ DHCP *someJobs }
		if code, body := apiGet(t, m, srv.URL+"/api/waves/w1"); code != 200 || json.Unmarshal(body, &w) != nil {
			t.Fatalf("%d %s", code, body)
		}
		return w.DHCP
	}
	if got := get(); got == nil || got.Count != 2 || !reflect.DeepEqual(got.Names, []string{"files", "pay"}) || len(got.IDs) != 2 || !contains(got.IDs, ids["files"]) || !contains(got.IDs, ids["pay"]) {
		t.Fatalf("%+v", got)
	}
	for _, name := range []string{"pay", "files"} {
		if err := m.Action(ids[name], "settings", `{"keep_mac": true}`); err != nil {
			t.Fatal(err)
		}
	}
	if got := get(); got != nil {
		t.Errorf("they get the same MAC addresses: %+v", got)
	}
}
