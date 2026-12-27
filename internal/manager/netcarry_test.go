package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/scp"
)

// A card that got tagged VLANs on the source and goes to a network of one VLAN: the copy is
// right, the new VM answers on its first address, and what was on the other VLANs is gone.
// It is said before starting, and goes when a network is chosen that lets them through.
func TestTheNewNetworkLetsLessThrough(t *testing.T) {
	m, _ := testManager(t)
	m.Dests["h"] = &Destination{Name: "h", Driver: "manual-test-none", Params: map[string]string{"network": "Edge1", "connection": "hci-1"}}
	m.Dests["by-hand"] = &Destination{Name: "by-hand", Driver: "manual"}
	mc := &inventory.Machine{Hostname: "fw1", Platform: "vmware", Firmware: "bios", CPUs: 2, MemoryMB: 4096, Disks: []inventory.Disk{{Name: "scsi0:0", Size: 1 << 30, Boot: true, Bootable: true}},
		NICs: []inventory.NIC{{Name: "Network adapter 1", MAC: "02:00:00:00:00:01", Network: "Management"}, {Name: "Network adapter 2", MAC: "02:00:00:00:00:02", Network: "All-VLANs"},
			{Name: "Network adapter 3", MAC: "02:00:00:00:00:03", Network: "Guests"}}}
	give := func(l ...*inventory.Carries) {
		m.Nodes["n1"] = &Node{ID: "n1", Kind: "agent", Name: "fw1", Machine: mc, Conn: "vc", VMRef: "vm-1",
			Origin: &Origin{Connection: "vc", Platform: "vsphere", Networks: []string{"Management", "All-VLANs", "Guests"}, Carries: l}}
	}
	all, one := &inventory.Carries{Tagged: inventory.AllVLANs}, func(id int) *inventory.Carries { return &inventory.Carries{VLAN: id} }
	give(one(10), all, &inventory.Carries{Tagged: "100-319"})
	said := func(j *Job) string { // what the page shows of it; each was written into the log
		if j.NetSaid == nil {
			return ""
		}
		var l []string
		for _, x := range *j.NetSaid {
			if !logHolds(j, "preflight: "+x) {
				t.Errorf("not in the log: %s", x)
			}
			if !strings.HasPrefix(x, togetherSaid) {
				l = append(l, x)
			}
		}
		return strings.Join(l, "\n")
	}
	// What the networks of the HCI let through was not read yet: what they have to is said.
	j, err := m.CreateJob(&Job{SourceNode: "n1", Target: &Target{Destination: "h", Networks: map[string]string{"Guests": "Edge1/Guests"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := said(j), taggedSaid+`Network adapter 2 (all), Network adapter 3 (100-319). If the system uses them (a router, a firewall, a host of VMs), the network of the new VM has to let them through, too: Network adapter 2 ("Edge1"), Network adapter 3 ("Edge1/Guests")`; got != want {
		t.Errorf("said at the set-up: %s\nwant %s", got, want)
	}

	// A check of the HCI reads it: what is said follows, with what to do there.
	const ifUsed = `. If the system uses them (a router, a firewall, a host of VMs), `
	const choose, trunkFirst = ifUsed + `choose one that does under "Change where it goes"`, ifUsed + `make a port group of the type "trunk" for them first and choose it under "Change where it goes"`
	read := func(nets map[string]*inventory.Carries) string {
		m.hciNetsRead("hci-1", nets)
		m.mu.Lock()
		defer m.mu.Unlock()
		return said(j)
	}
	const guests = `. The network chosen for the new VM does not let all of them through: Network adapter 3 ("Edge1/Guests")`
	hciNets := map[string]*inventory.Carries{"Edge1": {VLAN: 1, Tagged: inventory.AllVLANs}, "Edge1/guests": one(100)}
	if got, want := read(hciNets), taggedSaid+`Network adapter 3 (100-319)`+guests+choose; got != want {
		t.Errorf("read by a check: %s\nwant %s", got, want)
	}
	if got, want := read(map[string]*inventory.Carries{"Edge1": one(7), "Edge1/Guests": one(100)}), taggedSaid+`Network adapter 2 (all), Network adapter 3 (100-319). The network chosen for the new VM does not let all of them through: Network adapter 2 ("Edge1"), Network adapter 3 ("Edge1/Guests")`+trunkFirst; got != want {
		t.Errorf("no trunk there: %s\nwant %s", got, want)
	}
	hciNets["Edge1/Management"] = one(10)
	if got, want := read(hciNets), taggedSaid+`Network adapter 3 (100-319)`+guests+choose+"\n"+trunkSaid+`Network adapter 1 (VLAN 10, "Edge1"). Choose the network with the same VLAN under "Change where it goes": "Edge1/Management"`; got != want {
		t.Errorf("a network of the same VLAN there: %s\nwant %s", got, want)
	}
	m.mu.Lock()
	j.State = "done"
	m.mu.Unlock()
	if got := read(nil); !strings.Contains(got, trunkSaid) {
		t.Errorf("a machine that is through keeps what was said: %s", got)
	}
	j.State = "new"

	// The networks of one place in SCP, as SCP gives them.
	edge := func(id string, k *inventory.Carries, typ, vlan string) scp.Network {
		return scp.Network{Kind: "edge", SwitchName: "Edge1", PortID: id, PortName: id, PortType: typ, VLAN: vlan, Carries: k}
	}
	m.scpc.entry("scp-a").places = map[string]*scpPlace{placeKey("", "p1"): {Networks: []scp.Network{
		edge("vlan-10", one(10), "access", "10"), edge("vlan-110", one(110), "access", "110"),
		edge("trunk", &inventory.Carries{VLAN: 1, Tagged: inventory.AllVLANs}, "trunk", ""), edge("some", &inventory.Carries{VLAN: 1, Tagged: "100-200"}, "trunk", ""),
		{Kind: "classic", SwitchID: "sw", SwitchName: "Old switch"}, {Kind: "vpc", SubnetID: "s1", VPCName: "v", SubnetName: "s", CIDR: "192.0.2.0/24", Carries: &inventory.Carries{}},
	}}}
	put := func(nets ...string) string {
		m.mu.Lock()
		defer m.mu.Unlock()
		j.Target = &Target{Destination: "h", SCP: "scp-a", Pool: "p1"}
		for _, n := range nets {
			j.Target.Cards = append(j.Target.Cards, CardTarget{Network: n})
		}
		m.sayNets(j)
		return said(j)
	}
	for _, x := range []struct{ what, nets, want string }{
		{"a trunk for both", "edge:vlan-10 edge:trunk edge:trunk", ""},
		{"one VLAN for one of them", "edge:vlan-10 edge:vlan-110 edge:trunk", taggedSaid + `Network adapter 2 (all). The network chosen for the new VM does not let all of them through: Network adapter 2 ("Edge1 / vlan-110 (edge, VLAN 110)")` + choose},
		{"a trunk that has not all", "edge:vlan-10 edge:trunk edge:some", taggedSaid + `Network adapter 3 (100-319). The network chosen for the new VM does not let all of them through: Network adapter 3 ("Edge1 / some (edge, trunk)")` + choose},
		{"a tenant's subnet", "edge:vlan-10 vpc:s1 edge:trunk", taggedSaid + `Network adapter 2 (all). The network chosen for the new VM does not let all of them through: Network adapter 2 ("v / s (192.0.2.0/24)")` + choose},
		{"a switch of which it is not known", "edge:vlan-10 classic:sw edge:trunk", taggedSaid + `Network adapter 2 (all). If the system uses them (a router, a firewall, a host of VMs), the network of the new VM has to let them through, too: Network adapter 2 ("Old switch (classic)")`},
		{"another VLAN is a choice", "edge:vlan-110 edge:trunk edge:trunk", ""},
		{"a trunk for a card of one VLAN", "edge:trunk edge:trunk edge:trunk", trunkSaid + `Network adapter 1 (VLAN 10, "Edge1 / trunk (edge, trunk)"). Choose the network with the same VLAN under "Change where it goes": "Edge1 / vlan-10 (edge, VLAN 10)"`},
	} {
		if got := put(strings.Fields(x.nets)...); got != x.want {
			t.Errorf("%s: %s\nwant %s", x.what, got, x.want)
		}
	}
	// What the system has on its cards is known: of an agent, or from its disks after a copy. It
	// is said without an "if", and where it uses none of what the source hands it, nothing is.
	within := func(l ...*inventory.Within) {
		m.mu.Lock()
		defer m.mu.Unlock()
		for i := range mc.NICs {
			mc.NICs[i].Within = l[i]
		}
	}
	none, rooms := &inventory.Within{}, &inventory.Within{Tagged: "10,100-319", On: map[string]int{"198.51.100.1": 10}}
	const notRooms = `Network adapter 2 (10, 100-319). The network chosen for the new VM does not let all of them through: Network adapter 2 ("Edge1 / some (edge, trunk)"). Choose one that does under "Change where it goes"`
	for _, x := range []struct {
		what, nets string
		on         []*inventory.Within
		want       string
	}{
		{"it uses none", "edge:vlan-10 edge:vlan-110 edge:some", []*inventory.Within{none, none, none}, ""},
		{"it uses some of them", "edge:vlan-10 edge:some edge:some", []*inventory.Within{none, rooms, none}, usesSaid + notRooms},
		{"and the new network has them", "edge:vlan-10 edge:trunk edge:some", []*inventory.Within{none, rooms, none}, ""},
		{"it uses what never comes in", "edge:vlan-10 edge:trunk edge:trunk", []*inventory.Within{rooms, none, none}, ""},
		{"a host of VMs", "edge:vlan-10 edge:some edge:trunk", []*inventory.Within{none, {Tagged: "110", Others: true}, none}, taggedSaid + `Network adapter 2 (all). The network chosen for the new VM does not let all of them through: Network adapter 2 ("Edge1 / some (edge, trunk)")` + choose},
		{"a switch of which it is not known", "edge:vlan-10 classic:sw edge:trunk", []*inventory.Within{none, rooms, none}, usesSaid + `Network adapter 2 (10, 100-319). The network of the new VM has to let them through, too: Network adapter 2 ("Old switch (classic)")`},
	} {
		within(x.on...)
		if got := put(strings.Fields(x.nets)...); got != x.want {
			t.Errorf("%s: %s\nwant %s", x.what, got, x.want)
		}
	}
	m.mu.Lock()
	was := j.Destination
	j.Destination = "by-hand"
	if l := m.netLines(j, mc); len(l) != 1 || l[0] != usesSaid+"Network adapter 2 (10, 100-319). Connect the new VM to a network that lets them through, too" {
		t.Errorf("a new VM that a person makes: %q", l)
	}
	j.Destination = was
	m.mu.Unlock()
	within(nil, nil, nil)
	// The card that is left out takes its network with it.
	m.mu.Lock()
	j.CardsLeft = []string{mc.NICs[1].Key()}
	m.mu.Unlock()
	if got := put("edge:vlan-10", "edge:trunk"); got != "" {
		t.Errorf("with the second card left out: %s", got)
	}
	// A VM that a person makes: hcimig does not see what it is plugged into. And a platform
	// that does not say what its networks carry.
	m.mu.Lock()
	j.CardsLeft, j.Destination = nil, "by-hand"
	if l := m.netLines(j, mc); len(l) != 0 {
		t.Errorf("a destination by hand: %q", l)
	}
	j.Destination, j.Origin.Carries = "h", nil
	if l := m.netLines(j, mc); len(l) != 0 {
		t.Errorf("nothing told: %q", l)
	}
	m.mu.Unlock()
}

// The networks of the machines that a rule takes: each once, with how many machines it has
// and what it carries, so that nobody types 200 names.
func TestTheNetworksOfARule(t *testing.T) {
	m, srv := testManager(t)
	var calls int32
	net := func(cluster, name string, k *inventory.Carries) *Origin {
		return &Origin{Cluster: cluster, Networks: []string{name, "Backup"}, Carries: []*inventory.Carries{k, nil}}
	}
	rows := []vmRow{{Ref: "vm-1", Name: "web-1", Origin: net("A", "VLAN110", &inventory.Carries{VLAN: 110})}, {Ref: "vm-2", Name: "web-2", Origin: net("A", "vlan110", &inventory.Carries{VLAN: 110})},
		{Ref: "vm-3", Name: "fw", Origin: net("A", "Trunk", &inventory.Carries{Tagged: inventory.AllVLANs})}, {Ref: "vm-4", Name: "db", Origin: net("B", "Trunk", &inventory.Carries{VLAN: 7})}}
	connKinds["nets-test"] = listKind{rows: &rows, calls: &calls}
	t.Cleanup(func() { delete(connKinds, "nets-test") })
	m.mu.Lock()
	m.Conns["lab"] = &Connection{Name: "lab", Kind: "nets-test", URL: "https://vc.example/sdk", password: "x"}
	m.Conns["asleep"] = &Connection{Name: "asleep", Kind: "nets-test", URL: "https://vc2.example/sdk"} // nobody signed in since the restart
	m.Nodes["n1"] = &Node{ID: "n1", Kind: "agent", Name: "srv", Machine: &inventory.Machine{}, Origin: &Origin{Site: "local", Platform: "agent", Networks: []string{"192.0.2.0/24"}}}
	m.mu.Unlock()
	ask := func(match string) string {
		t.Helper()
		code, body := apiPost(t, m, srv.URL+"/api/mappings/networks", `{"match":`+match+`}`)
		if code != 200 {
			t.Fatalf("%s: %d %s", match, code, body)
		}
		return strings.TrimSpace(string(body))
	}
	for match, want := range map[string]string{
		`{"connection":"lab","cluster":"A"}`: `{"networks":[{"name":"Backup","vms":3},{"name":"Trunk","vms":1,"carries":{"tagged":"all"}},{"name":"VLAN110","vms":2,"carries":{"vlan":110}}],"unread":[]}`,
		// Two networks of one name that are not the same: nothing is said of it.
		`{}`:              `{"networks":[{"name":"192.0.2.0/24","vms":1},{"name":"Backup","vms":4},{"name":"Trunk","vms":2},{"name":"VLAN110","vms":2,"carries":{"vlan":110}}],"unread":["asleep"]}`,
		`{"name":"web*"}`: `{"networks":[{"name":"Backup","vms":2},{"name":"VLAN110","vms":2,"carries":{"vlan":110}}],"unread":["asleep"]}`,
	} {
		if got := ask(match); got != want {
			t.Errorf("%s:\n got %s\nwant %s", match, got, want)
		}
	}
	// Those chosen for a batch.
	for body, want := range map[string]string{
		`{"connection":"lab","refs":["vm-3","vm-9"]}`:       `{"networks":[{"name":"Backup","vms":1},{"name":"Trunk","vms":1,"carries":{"tagged":"all"}}],"unread":[]}`,
		`{"connection":"lab","select":{"cluster":"B"}}`:     `{"networks":[{"name":"Backup","vms":1},{"name":"Trunk","vms":1,"carries":{"vlan":7}}],"unread":[]}`,
		`{"connection":"lab","select":{"all":true}}`:        `{"networks":[{"name":"Backup","vms":4},{"name":"Trunk","vms":2},{"name":"VLAN110","vms":2,"carries":{"vlan":110}}],"unread":[]}`,
		`{"connection":"lab","select":{"q":"nothing-has"}}`: `{"networks":[],"unread":[]}`,
	} {
		if code, b := apiPost(t, m, srv.URL+"/api/mappings/networks", body); code != 200 || strings.TrimSpace(string(b)) != want {
			t.Errorf("%s:\n got %d %s\nwant %s", body, code, b, want)
		}
	}
	if calls != 1 {
		t.Errorf("the platform was asked %d times for one list", calls)
	}
	// An operator sees those of the connections it may use, and writes no rules.
	if code, b := apiPost(t, m, srv.URL+"/api/accounts", `{"name":"op","role":"operator","password":"`+auditPW+`","scope":{"connections":["lab"]}}`); code != 200 {
		t.Fatalf("the account: %d %s", code, b)
	}
	op := login(t, srv.URL, "op", auditPW)
	for body, want := range map[string]int{`{"connection":"lab","refs":["vm-1"]}`: 200, `{"connection":"asleep","refs":["vm-1"]}`: 404, `{"match":{"connection":"lab"}}`: 403, `{}`: 403} {
		if code, b := asTok(t, "POST", srv.URL+"/api/mappings/networks", op, body); code != want {
			t.Errorf("an operator, %s: %d %s", body, code, b)
		}
	}
}

// Which VLANs a Linux works with is known once its disks are copied, or from its agent. Until
// then the line about what its network hands it has an "if"; after it the line names those it
// uses, or goes.
func TestWhatALinuxHasOnItsCards(t *testing.T) {
	m, _ := testManager(t)
	j, n := restartWaitRig(t, m, "src", "gw01")
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests[j.Destination].Driver = "x"
	card := func(name string) inventory.NIC {
		return inventory.NIC{Name: name, MAC: "02:00:00:00:00:0" + name[len(name)-1:]}
	}
	n.Machine.Platform, n.Machine.NICs = "vmware", []inventory.NIC{card("Network adapter 1"), card("Network adapter 2")}
	n.Origin = &Origin{Platform: "vsphere", Networks: []string{"Office", "Trunk"}, Carries: []*inventory.Carries{{VLAN: 7}, {Tagged: inventory.AllVLANs}}}
	j.Origin = n.Origin
	m.sayNets(j)
	said := func() string { return strings.Join(*j.NetSaid, "\n") }
	if got := said(); !strings.HasPrefix(got, taggedSaid+"Network adapter 2 (all). If the system uses them") {
		t.Fatalf("before the first copy: %s", got)
	}
	now := time.Now().UTC()
	linux := func(w *inventory.Within) *inventory.GuestLook {
		return &inventory.GuestLook{Platform: "linux", OS: "Debian GNU/Linux 12 (bookworm)", Facts: &inventory.GuestFacts{Within: w}}
	}
	looked(m, j, now.Add(-9*time.Minute), linux(nil)) // settings that name no card
	if got := said(); !strings.Contains(got, "If the system uses them") {
		t.Errorf("it is not known: %s", got)
	}
	looked(m, j, now.Add(-6*time.Minute), linux(&inventory.Within{Tagged: "10,20,30"}))
	if got := said(); !strings.HasPrefix(got, usesSaid+"Network adapter 2 (10, 20, 30). The network of the new VM has to let them through, too: Network adapter 2 (") {
		t.Errorf("three VLANs in its settings: %s", got)
	}
	// Its reader reports the VM again, and knows nothing of that.
	fresh := *n.Machine
	fresh.NICs, fresh.Disks = []inventory.NIC{card("Network adapter 1"), card("Network adapter 2")}, append([]inventory.Disk(nil), n.Machine.Disks...)
	if mc := seenOS(n, &fresh); mc.NICs[0].Within != nil || mc.NICs[1].Within == nil || fresh.NICs[1].Within != nil {
		t.Errorf("read again: %+v", mc.NICs)
	}
	looked(m, j, now.Add(-3*time.Minute), linux(&inventory.Within{}))
	if got := said(); got != "" {
		t.Errorf("it uses none: %s", got)
	}

	// An agent says it itself, with every inventory.
	n.Machine.Platform, n.Origin, j.Origin, n.SeenWithin, n.JobID = "linux", nil, nil, nil, j.ID
	n.Machine.NICs = []inventory.NIC{{Name: "eth0", MAC: "02:00:00:00:00:01", Within: &inventory.Within{}}}
	m.sayNets(j)
	if got := said(); got != "" {
		t.Errorf("no VLAN: %s", got)
	}
	fresh = *n.Machine
	fresh.NICs = []inventory.NIC{{Name: "eth0", MAC: "02:00:00:00:00:01", Within: &inventory.Within{Tagged: "20"}}}
	m.mu.Unlock()
	m.noteMachine(n.ID, n.Secret, &fresh)
	m.mu.Lock()
	if got := said(); !strings.HasPrefix(got, usesSaid+"eth0 (20). ") || !logHolds(j, "preflight: "+got) {
		t.Errorf("a VLAN was added on the source: %s", got)
	}
}
