package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
	"hcimig/internal/transfer"
)

// A card with several addresses gets one in a subnet of an SCP tenant, and elsewhere when a
// person gave it an address of another network. That is said when the network is chosen.
func TestACardThatGetsOneAddressOfSeveral(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	subnets := []scp.Network{{Kind: "vpc", SubnetID: "same", SubnetName: "same", VPCName: "one", CIDR: "192.0.2.0/24", Gateway: "192.0.2.1"},
		{Kind: "vpc", SubnetID: "new", SubnetName: "new", VPCName: "one", CIDR: "203.0.113.0/24", Gateway: "203.0.113.1"}}
	place := func(nets []scp.Network) {
		m.scpc.mu.Lock()
		defer m.scpc.mu.Unlock()
		m.scpc.entry("scp-a").places = map[string]*scpPlace{placeKey("t1", "p1"): {Networks: nets}}
	}
	place(subnets)
	to := func(i int, ip string) *Target {
		return &Target{SCP: "scp-a", Tenant: "t1", Pool: "p1", Cards: []CardTarget{{Network: netRef(subnets[i]), IP: ip}}}
	}
	const several = "on the source the network card ens192 has several addresses, and "
	four := []string{"192.0.2.10/24", "192.0.2.11/24", "192.0.2.12/24", "192.0.2.13/24"}
	m.mu.Lock()
	defer m.mu.Unlock()
	for name, x := range map[string]struct {
		addrs, seen []string
		set         func(j *Job, nic *inventory.NIC)
		want        string // the line
		keeps, gone string // the view
	}{
		"a subnet with the source's range": {addrs: four, set: func(j *Job, _ *inventory.NIC) { j.Target = to(0, "") }, keeps: "192.0.2.10", gone: "192.0.2.11 192.0.2.12 192.0.2.13",
			want: several + `in the tenant's subnet SCP gives it one: 192.0.2.10. Tell whoever uses 192.0.2.11, 192.0.2.12, 192.0.2.13 before the cutover. If another one is to stay, enter it under Settings, "Address on the new VM"`},
		"and another of them chosen": {addrs: four, set: func(j *Job, _ *inventory.NIC) { j.Target = to(0, "192.0.2.12") }, keeps: "192.0.2.10", gone: "192.0.2.10 192.0.2.11 192.0.2.13",
			want: several + `in the tenant's subnet SCP gives it one: 192.0.2.12. Tell whoever uses 192.0.2.10, 192.0.2.11, 192.0.2.13 before the cutover. If another one is to stay, enter it under Settings, "Address on the new VM"`},
		"a subnet of another range": {addrs: four, set: func(j *Job, _ *inventory.NIC) { j.Target = to(1, "") }, gone: "192.0.2.10 192.0.2.11 192.0.2.12 192.0.2.13",
			want: several + `in the tenant's subnet SCP gives it one, which it chooses. Enter one under Settings, "Address on the new VM", and tell whoever uses the old ones before the cutover: 192.0.2.10, 192.0.2.11, 192.0.2.12, 192.0.2.13`},
		"and one of it chosen": {addrs: four[:2], set: func(j *Job, _ *inventory.NIC) { j.Target = to(1, "203.0.113.20") }, gone: "192.0.2.10 192.0.2.11",
			want: several + `in the tenant's subnet SCP gives it one: 203.0.113.20. Tell whoever uses 192.0.2.10, 192.0.2.11 before the cutover`},
		"its platform saw them": {seen: []string{"192.0.2.10", "fe80::1", "192.0.2.11"}, set: func(j *Job, _ *inventory.NIC) { j.Target = to(0, "") }, keeps: "192.0.2.10", gone: "192.0.2.11",
			want: several + `in the tenant's subnet SCP gives it one: 192.0.2.10. Tell whoever uses 192.0.2.11 before the cutover. If another one is to stay, enter it under Settings, "Address on the new VM"`},
		"one address is one address":               {addrs: four[:1], set: func(j *Job, _ *inventory.NIC) { j.Target = to(0, "") }, keeps: "192.0.2.10"},
		"which is another one in another range":    {addrs: four[:1], set: func(j *Job, _ *inventory.NIC) { j.Target = to(1, "") }, gone: "192.0.2.10"},
		"the subnet's router is no address for it": {addrs: []string{"192.0.2.1/24"}, set: func(j *Job, _ *inventory.NIC) { j.Target = to(0, "") }, gone: "192.0.2.1"},
		"the others are in VLANs": {addrs: append([]string{"198.51.100.9/25"}, four...), set: func(j *Job, n *inventory.NIC) {
			j.Target = to(0, "")
			n.Within = &inventory.Within{Tagged: "20-23", On: map[string]int{"192.0.2.10": 20, "192.0.2.11": 21, "192.0.2.12": 22, "192.0.2.13": 23}}
		}, gone: "198.51.100.9"},
		"another server's address moves on its own": {addrs: four[:2], set: func(j *Job, _ *inventory.NIC) {
			j.Target = to(0, "")
			j.StandIns = []inventory.StandIn{{Kind: "cluster", Addrs: []string{"192.0.2.11"}}}
		}, keeps: "192.0.2.10"},
		"no tenant: all come along": {addrs: four},
		"no tenant, and an address of another network": {addrs: four[:3], set: func(j *Job, _ *inventory.NIC) {
			j.NewAddrs = []CardAddress{{Address: "198.51.100.20/25"}}
		}, gone: "192.0.2.10 192.0.2.11 192.0.2.12",
			want: several + "one new address takes their place: 198.51.100.20. Tell whoever uses 192.0.2.10, 192.0.2.11, 192.0.2.12 before the cutover"},
		"no tenant, and another address of its own network": {addrs: four, set: func(j *Job, _ *inventory.NIC) {
			j.NewAddrs = []CardAddress{{Address: "192.0.2.40/24"}}
		}, gone: "192.0.2.10"},
		"no tenant, and the other one is of the new network": {addrs: []string{"192.0.2.10/24", "198.51.100.9/25"}, set: func(j *Job, _ *inventory.NIC) {
			j.NewAddrs = []CardAddress{{Address: "198.51.100.20/25"}}
		}, gone: "192.0.2.10"},
	} {
		j, src, _ := moving(m, "n", func(j *Job, src, _ *Node) {
			n := &src.Machine.NICs[0]
			n.Addrs, n.Seen = x.addrs, x.seen
			if x.set != nil {
				x.set(j, n)
			}
		})
		if got := strings.Join(m.oneAddrLines(j, src.Machine), "|"); got != x.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, x.want)
		}
		if v := m.addressViews(j)[0]; v.Keeps != x.keeps || strings.Join(v.Gone, " ") != x.gone {
			t.Errorf("%s: shown: keeps %q, gone %q", name, v.Keeps, v.Gone)
		}
		if l := m.cutoverCheckOf(j).Addresses; (len(l) == 1) != (x.gone != "") {
			t.Errorf("%s: in the Cut over dialog: %+v", name, l)
		}
	}

	// One address from DHCP is another one in another subnet, as it is meant: not for the dialog.
	for dhcp, want := range map[string]int{"": 1, "192.0.2.10": 0} {
		j, _, _ := moving(m, "n", func(j *Job, src, _ *Node) {
			src.Machine.NICs[0].Addrs, src.Machine.NICs[0].DHCP, j.Target = four[:1], dhcp, to(1, "")
		})
		if l := m.cutoverCheckOf(j).Addresses; len(l) != want {
			t.Errorf("DHCP %q: %+v", dhcp, l)
		}
		if s := m.addressWords(j); s != "card 1: SCP chooses it" {
			t.Errorf("the record says %q", s)
		}
	}

	// Of many the first are named.
	var many []string
	for i := 0; i < 40; i++ {
		many = append(many, "192.0.2."+itoa(100+i)+"/24")
	}
	j, src, _ := moving(m, "n", func(j *Job, src, _ *Node) { src.Machine.NICs[0].Addrs, j.Target = many, to(0, "") })
	if l := m.oneAddrLines(j, src.Machine); len(l) != 1 || !strings.Contains(l[0], "Tell whoever uses 192.0.2.101, 192.0.2.102, 192.0.2.103, 192.0.2.104, 192.0.2.105, 192.0.2.106, +33 before") {
		t.Fatalf("forty: %q", l)
	}

	// A choice says it anew. A manager that was started again has not read SCP yet: what it said
	// stays, and is looked at when it has.
	m.sayNets(j)
	if err := m.setAddresses(j, []CardChoice{{Card: 1, CardAddress: CardAddress{Address: "192.0.2.120"}}}); err != nil || !strings.Contains((*j.NetSaid)[0], "gives it one: 192.0.2.120.") {
		t.Fatalf("%v, %q", err, *j.NetSaid)
	}
	was := (*j.NetSaid)[0]
	place(nil)
	m.scpc.mu.Lock()
	m.scpc.entry("scp-a").places = nil
	m.scpc.mu.Unlock()
	src.Machine.NICs[0].Addrs = many[:3]
	if m.sayNets(j); len(*j.NetSaid) != 1 || (*j.NetSaid)[0] != was {
		t.Fatalf("forgotten: %q", *j.NetSaid)
	}
	place(subnets)
	m.mu.Unlock()
	m.scpNetsRead("scp-a", "t1", "p1", nil, m.scpc.place("scp-a", "t1", "p1"))
	m.mu.Lock()
	if !strings.Contains((*j.NetSaid)[0], "Tell whoever uses 192.0.2.100, 192.0.2.101, 192.0.2.102 before") {
		t.Fatalf("not said anew: %q", *j.NetSaid)
	}
}

// In a tenant's subnet the new VM keeps the source's address when it belongs there and nobody
// chose another. SCP is asked for it, and one that it refuses is no reason to fail.
func TestSCPIsAskedForTheSourcesAddress(t *testing.T) {
	for name, x := range map[string]struct {
		addrs, seen  []string
		log, refuse  string
		want, wantIP string
	}{
		"its first":                        {addrs: []string{"192.168.77.10/24", "192.168.77.11/24"}, wantIP: "192.168.77.10"},
		"the one that its settings have":   {addrs: []string{"192.168.77.10/24", "192.168.77.11/24"}, log: "[finalize] RESULT addrs=192.168.77.11", wantIP: "192.168.77.11"},
		"its platform saw an older one":    {seen: []string{"192.168.77.9"}, log: "[finalize] RESULT addrs=192.168.77.10", wantIP: "192.168.77.10"},
		"none of it belongs there":         {addrs: []string{"192.0.2.10/24"}},
		"somebody has it: SCP chooses one": {addrs: []string{"192.168.77.10/24"}, refuse: "192.168.77.10", want: "SCP does not give the new VM the source's address 192.168.77.10 (SCP refused PUT"},
	} {
		m, f := scpSetup(t, t.TempDir())
		f.RefuseIP = x.refuse
		m.mu.Lock()
		scpNode(m, "s1", "00:50:56:00:00:01")
		m.Nodes["s1"].Machine.NICs[0].Addrs, m.Nodes["s1"].Machine.NICs[0].Seen = x.addrs, x.seen
		m.mu.Unlock()
		j, err := m.CreateJob(&Job{SourceNode: "s1", Target: &Target{Pool: scptest.PoolA, Tenant: "tenant-one", Cards: []CardTarget{{Network: "one-subnet"}}}})
		if err != nil {
			t.Fatal(err)
		}
		mac := "fe:fc:fe:aa:00:" + j.ID[:2]
		f.AddServer("vm-"+j.ID, scptest.PoolA, mac, j.Spec.CPUs, j.Spec.MemoryMB, 10240)
		m.mu.Lock()
		j.State, j.StartDest, j.VM = "cutover", true, &dest.VM{ID: "1", Name: "vm-" + j.ID, MACs: []string{mac}}
		j.Passes = []Pass{{Final: true, Start: time.Now()}}
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes\n" + x.log}, "")
		m.mu.Unlock()
		s, log := f.Server("vm-"+j.ID), jobLog(m, j)
		if j.State != "done" || j.SCP.State != "done" || s.CardNetwork != "vpc:sub-1" || s.IP != x.wantIP {
			t.Errorf("%s: %s, %s, %s has %q, want %q\n%s", name, j.State, j.SCP.State, s.CardNetwork, s.IP, x.wantIP, log)
		}
		if said := strings.Contains(log, "SCP does not give the new VM"); said != (x.want != "") || !strings.Contains(log, x.want) {
			t.Errorf("%s: the record:\n%s", name, log)
		}
		if a := vmAddrText(j); a != x.wantIP {
			t.Errorf("%s: known of the new VM: %q", name, a)
		}
	}
}

func vmAddrText(j *Job) string {
	var l []string
	for _, a := range j.VMAddrs {
		l = append(l, a.Addrs...)
	}
	return strings.Join(l, " ")
}
