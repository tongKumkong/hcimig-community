package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/scp"
	"hcimig/internal/transfer"
)

const (
	newVMMAC  = "fe:fc:fe:00:00:01"
	newVMMAC2 = "fe:fc:fe:00:00:02"
)

// moving makes a machine that is being copied: the source has 192.0.2.10 behind the
// router 192.0.2.1, and the new VM's boot image reported from 198.51.100.77. set
// changes it before anything is looked at. m.mu held.
func moving(m *Manager, id string, set func(j *Job, src, rcv *Node)) (*Job, *Node, *Node) {
	src := &Node{ID: "src-" + id, Name: id, Kind: "agent", LastSeen: time.Now(), tookAt: takesOrders, wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Platform: "linux", NICs: []inventory.NIC{{Name: "ens192", MAC: srcMAC, Addrs: []string{"192.0.2.10/24"}, Gateway: "192.0.2.1"}}}}
	rcv := &Node{ID: "rcv-" + id, Name: "vm-" + id, Kind: "receiver", JobID: id, LastSeen: time.Now(), wake: make(chan struct{}, 1), Remote: "198.51.100.77:40000",
		Knows: []string{KnowsNewAddress}, Nets: []CardNet{{MAC: newVMMAC, Addr: "198.51.100.77/25", GW: "198.51.100.1"}}}
	j := &Job{ID: id, Name: id, Destination: "a", State: "synced", StartDest: true, KeepAgent: true, SourceNode: src.ID, Receiver: rcv.ID, PassNo: 1,
		VM: &dest.VM{ID: "1", Name: id, MACs: []string{newVMMAC}}, Spec: &dest.VMSpec{Name: id, NICs: make([]dest.NICSpec, 1)}, Params: map[string]string{}}
	if set != nil {
		set(j, src, rcv)
	}
	m.Nodes[src.ID], m.Nodes[rcv.ID], m.Jobs[id] = src, rcv, j
	return j, src, rcv
}

// netLooked answers the look that the new VM n was asked for: who (address -> MAC
// address, "?" for one that could not be looked for); the others are silent. It
// returns what was asked. m.mu held.
func netLooked(t *testing.T, m *Manager, n *Node, who map[string]string) string {
	t.Helper()
	m.netsLook(n)
	c := told(n, "addr-probe")
	if c == nil {
		return ""
	}
	r := addrlook.Result{Verdict: addrlook.Clear}
	for _, it := range addrlook.ParseItems(c.Options["addrs"]) {
		f := addrlook.Found{Item: it}
		switch mac := who[it.IP]; mac {
		case "":
		case "?":
			f.NotLooked, r.Verdict = "no card", addrlook.NotKnown
		default:
			f.MAC, f.Iface, r.Verdict = mac, "eth0", addrlook.Answered
		}
		r.Found = append(r.Found, f)
	}
	n.Status, _ = json.Marshal(transfer.Status{AddrLook: &transfer.AddrLook{ID: c.Options["id"], Result: r.String()}})
	m.netsLooked(n)
	n.queue = nil
	return c.Options["addrs"]
}

// A card is said to be on another network only where that is known: its own network
// does not hold the source's address, and neither the source nor its router is there.
func TestAnotherNetworkIsSaidOnlyWhenItIsKnown(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	defer m.mu.Unlock()
	const router, asked = "00:50:56:00:00:fe", "192.0.2.1#0 192.0.2.10#0"
	for name, x := range map[string]struct {
		set   func(j *Job, src, rcv *Node)
		who   map[string]string
		ask   string // what is looked for
		other bool
		may   bool
	}{
		"nobody of the source's network is there": {ask: asked, other: true},
		"its router answers":                      {who: map[string]string{"192.0.2.1": router}, ask: asked},
		"the source itself answers":               {who: map[string]string{"192.0.2.10": srcMAC}, ask: asked},
		"it could not be looked":                  {who: map[string]string{"192.0.2.1": "?"}, ask: asked},
		"the new VM's network holds the address": {set: func(_ *Job, _, rcv *Node) {
			rcv.Nets[0].Addr, rcv.Nets[0].GW = "192.0.2.200/24", ""
		}},
		"the source has it from DHCP": {set: func(_ *Job, src, _ *Node) { src.Machine.NICs[0].DHCP = "192.0.2.10" }},
		"VMware Tools say that it is from DHCP": {set: func(_ *Job, src, _ *Node) {
			c := &src.Machine.NICs[0]
			c.Addrs, c.Seen, c.DHCP = nil, []string{"192.0.2.10"}, "192.0.2.10"
		}},
		"only its second address is from DHCP": {set: func(_ *Job, src, _ *Node) {
			src.Machine.NICs[0].Addrs, src.Machine.NICs[0].DHCP = append(src.Machine.NICs[0].Addrs, "192.0.2.77/24"), "192.0.2.77"
		}, ask: asked + " 192.0.2.77#0", other: true},
		"the source runs the boot image": {set: func(_ *Job, src, _ *Node) { src.Machine.BootImage = true }},
		"the source is silent, its router is known": {set: func(_ *Job, src, _ *Node) { src.LastSeen = time.Now().Add(-time.Hour) },
			ask: "192.0.2.1#0", other: true},
		"the source is silent, and no router is known": {set: func(_ *Job, src, _ *Node) {
			src.LastSeen, src.Machine.NICs[0].Gateway = time.Now().Add(-time.Hour), ""
		}},
		"an agent from before the router was reported": {set: func(_ *Job, src, _ *Node) { src.Machine.NICs[0].Gateway = "" },
			ask: "192.0.2.10#0", other: true, may: true},
		"the source has a second address inside": {set: func(_ *Job, src, _ *Node) {
			src.Machine.NICs[0].Addrs = append(src.Machine.NICs[0].Addrs, "198.51.100.9/25")
		}},
		"its second address is in a VLAN of its own": {set: func(_ *Job, src, _ *Node) {
			c := &src.Machine.NICs[0]
			c.Addrs, c.Within = append(c.Addrs, "198.51.100.9/25"), &inventory.Within{Tagged: "20", On: map[string]int{"198.51.100.9": 20}}
		}, ask: asked, other: true},
		"its router is in a VLAN": {set: func(_ *Job, src, _ *Node) {
			c := &src.Machine.NICs[0]
			c.Addrs, c.Gateway = append(c.Addrs, "198.51.100.9/25"), "198.51.100.1"
			c.Within = &inventory.Within{Tagged: "20", On: map[string]int{"198.51.100.9": 20}}
		}, ask: "192.0.2.10#0", other: true},
		"a person said that it stays": {set: func(j *Job, _, _ *Node) { j.NewAddrs = []CardAddress{{}} }},
		"the cutover runs":            {set: func(j *Job, _, _ *Node) { j.State = "cutover" }},
		"SCP moves the card": {set: func(j *Job, _, _ *Node) {
			j.Target = &Target{SCP: "s", Pool: "p", Cards: []CardTarget{{Network: "classic:1"}}}
		}},
		"no address of the source is known": {set: func(_ *Job, src, _ *Node) { src.Machine.NICs[0].Addrs = nil }},
		"the boot image says no networks":   {set: func(_ *Job, _, rcv *Node) { rcv.Nets = nil }},
	} {
		j, _, rcv := moving(m, "n", x.set)
		if got := netLooked(t, m, rcv, x.who); got != x.ask {
			t.Errorf("%s: looked for %q, want %q", name, got, x.ask)
		}
		v := m.addressViews(j)[0]
		if (len(j.OtherNet) == 1) != x.other || v.Other != x.other || v.MayAsk != x.may {
			t.Errorf("%s: %+v, shown %+v", name, j.OtherNet, v)
		}
		said := strings.Contains(strings.Join(j.Log, "\n"), "network card 1 of the new VM is on 198.51.100.0/25, another network than the source's: 192.0.2.10 cannot work there")
		if said != x.other {
			t.Errorf("%s: the record: %q", name, j.Log)
		}
		// Nothing is asked twice, and nothing waits for it.
		if again := netLooked(t, m, rcv, nil); again != "" || j.State == "failed" {
			t.Errorf("%s: asked again for %q, state %s", name, again, j.State)
		}
	}
}

// The order says what it is for (an answer is no fault then), and an answer that
// never comes ends the wait.
func TestTheLookAtTheNetworkIsNoCheck(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j, _, rcv := moving(m, "n", nil)
	m.netsLook(rcv)
	o := told(rcv, "addr-probe").Options
	if o["for"] != "network" || o["cards"] != "1" || o["id"] == "" {
		t.Fatalf("the order: %v", o)
	}
	rcv.Status = json.RawMessage(`{"addr_look":{"id":"another","result":"clear 192.0.2.1#0=- 192.0.2.10#0=-"}}`)
	m.netsLooked(rcv)
	if j.netLook == nil || j.OtherNet != nil {
		t.Fatal("another look's answer was taken")
	}
	j.netLook.at = time.Now().Add(-time.Hour)
	m.netsLooked(rcv)
	if j.netLook != nil || j.OtherNet != nil {
		t.Fatal("no answer: nothing is known")
	}
	// A new VM that was made again, on the source's network, is not another one.
	j.OtherNet = []OtherNet{{Card: 1}}
	rcv.Nets, rcv.netsSeen = []CardNet{{MAC: newVMMAC, Addr: "192.0.2.77/24"}}, false
	if netLooked(t, m, rcv, nil); j.OtherNet != nil {
		t.Fatalf("the old finding stays: %+v", j.OtherNet)
	}
}

// A chosen address is looked for once, on its card, and it is said when somebody has it.
func TestAChosenAddressIsLookedFor(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j, _, rcv := moving(m, "n", nil)
	netLooked(t, m, rcv, nil)
	const taken = "00:50:56:00:00:20"
	for _, x := range []struct{ addr, ask, by string }{
		{"198.51.100.20/25", "198.51.100.20#0", taken},
		{"198.51.100.21/25", "198.51.100.21#0", ""},
		{"203.0.113.20/24", "", ""}, // not in the network that the card is on now
	} {
		if err := m.setAddresses(j, []CardChoice{{Card: 1, CardAddress: CardAddress{Address: x.addr}}}); err != nil {
			t.Fatal(err)
		}
		j.Log = nil
		if got := netLooked(t, m, rcv, map[string]string{"198.51.100.20": taken}); got != x.ask || j.NewAddrs[0].TakenBy != x.by {
			t.Errorf("%s: looked for %q, %+v", x.addr, got, j.NewAddrs)
		}
		if said := strings.Contains(strings.Join(j.Log, "\n"), takenText(1, "198.51.100.20", taken)); said != (x.by != "") {
			t.Errorf("%s: the record: %q", x.addr, j.Log)
		}
		if again := netLooked(t, m, rcv, nil); again != "" {
			t.Errorf("%s: asked again for %q", x.addr, again)
		}
	}
}

// An address that another machine gets already is refused with the name of that machine,
// but not to somebody who does not see it.
func TestAnAddressOfAnothersMachine(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	var mine, theirs *Job
	m.locked(func() {
		mine, _, _ = moving(m, "mine", nil)
		theirs, _, _ = moving(m, "theirs", nil)
		mine.Account, theirs.Account = "op", "other"
		theirs.NewAddrs = []CardAddress{{Address: "198.51.100.20/25"}}
	})
	op := &Account{Name: "op", Role: RoleOperator, Scope: Scope{Destinations: []string{mine.Destination}}}
	for _, x := range []struct {
		a    *Account
		name string
	}{{nil, theirs.Name}, {op, "another machine"}} {
		_, err := m.SetAddresses(mine.ID, []CardChoice{{Card: 1, CardAddress: CardAddress{Address: "198.51.100.20/25"}}}, x.a)
		if want := "card 1: 198.51.100.20 is the new address of " + x.name + " as well, on the same network"; err == nil || err.Error() != want {
			t.Errorf("%v, want %s", err, want)
		}
	}
}

// Of a thousand machines, the ones that still need an address are found by it, and a
// wave says how many of its own do.
func TestMachinesThatNeedAnAddressAreFound(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Waves = map[string]*Wave{"w": {Name: "w"}}
	for _, id := range []string{"moves", "stays", "chosen"} {
		j, _, _ := moving(m, id, func(j *Job, _, _ *Node) { j.Wave = "w" })
		if id != "stays" {
			j.OtherNet = []OtherNet{{Card: 1, Addrs: []string{"192.0.2.10"}, Network: "198.51.100.0/25"}}
		}
		if id == "chosen" {
			j.NewAddrs = []CardAddress{{}}
		}
	}
	m.mu.Unlock()
	if _, out := api(t, m, srv, "GET", "/api/machines?other_network=yes", nil); fmt.Sprint(out["total"]) != "1" || !strings.Contains(fmt.Sprint(out["machines"]), "moves") {
		t.Fatalf("the filter: %v", out)
	}
	if _, out := api(t, m, srv, "GET", "/api/waves/w", nil); !strings.Contains(fmt.Sprint(out["counts"]), "other_network:1") {
		t.Fatalf("the wave: %v", out["counts"])
	}
	if _, out := api(t, m, srv, "GET", "/api/jobs/moves/cutover-check", nil); !strings.Contains(fmt.Sprint(out["addresses"]), "other_network:true") {
		t.Fatalf("the check before the cutover: %v", out["addresses"])
	}
	if _, out := api(t, m, srv, "GET", "/api/jobs/stays/cutover-check", nil); out["can"] != true || out["addresses"] != nil {
		t.Fatalf("nothing to say of a machine that stays in its network: %v", out["addresses"])
	}
}

func TestAddressesAreChecked(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	defer m.mu.Unlock()
	two := func(j *Job, src, _ *Node) {
		src.Machine.NICs = append(src.Machine.NICs, inventory.NIC{Name: "ens224", Addrs: []string{"203.0.113.10/24"}})
		j.Spec.NICs, j.VM.MACs = make([]dest.NICSpec, 2), []string{newVMMAC, newVMMAC2}
	}
	one := func(a, gw string, dns ...string) []CardChoice {
		return []CardChoice{{Card: 1, CardAddress: CardAddress{Address: a, Gateway: gw, DNS: dns}}}
	}
	for _, x := range []struct {
		give []CardChoice
		want string // the error's words; "=…" what is kept
		set  func(j *Job, src, rcv *Node)
	}{
		{give: one("198.51.100.20/25", "198.51.100.1", "198.51.100.53", "198.51.100.53", "203.0.113.53"), want: "=198.51.100.20/25 198.51.100.1 [198.51.100.53 203.0.113.53]"},
		{give: one(" 198.51.100.20 ", ""), want: "=198.51.100.20/25  []"}, // the new VM's own network says how long
		{give: one("198.51.100.20/255.255.255.0", ""), want: "=198.51.100.20/24  []"},
		{give: one("203.0.113.20", ""), want: "card 1: give 203.0.113.20 with the length of its network, for example 203.0.113.20/24"},
		{give: one("203.0.113.20/24", ""), want: "=203.0.113.20/24  []"}, // another network later
		{give: one("", ""), want: "=  []"},
		{give: one("", "198.51.100.1"), want: "give the new address as well"},
		{give: one("", "", "198.51.100.53"), want: "give the new address as well"},
		{give: one("shop", ""), want: `"shop" is not an IPv4 address`},
		{give: one("2001:db8::20/64", ""), want: `"2001:db8::20" is not an IPv4 address`},
		{give: one("127.0.0.1/8", ""), want: `"127.0.0.1" is not an IPv4 address`},
		{give: one("198.51.100.20/31", ""), want: "a number from 1 to 30"},
		{give: one("198.51.100.20/255.0.255.0", ""), want: "a number from 1 to 30"},
		{give: one("198.51.100.127/25", ""), want: "the first or the last address of the network 198.51.100.0/25"},
		{give: one("198.51.100.128/25", ""), want: "the first or the last address of the network 198.51.100.128/25"},
		{give: one("198.51.100.20/25", "198.51.100.129"), want: "the gateway 198.51.100.129 is not in the network 198.51.100.0/25"},
		{give: one("198.51.100.20/25", "198.51.100.20"), want: "as the new address and as its gateway"},
		{give: one("198.51.100.20/25", "router"), want: `the gateway "router" is not an IPv4 address`},
		{give: one("198.51.100.20/25", "", "dns.example"), want: `the DNS server "dns.example" is not an IPv4 address`},
		{give: nil, want: "give the cards"},
		{give: []CardChoice{{Card: 2}}, want: "card 2: the new VM has 1 network card(s), counted from 1"},
		{give: []CardChoice{{}}, want: "card 0: the new VM has 1 network card(s)"},
		{give: append(one("198.51.100.20/25", ""), one("198.51.100.21/25", "")...), want: "card 1 is given twice"},
		{give: []CardChoice{{Card: 1, CardAddress: CardAddress{Address: "198.51.100.20/25"}}, {Card: 2, CardAddress: CardAddress{Address: "198.51.100.20/24"}}}, set: two, want: "card 1 and card 2 have one address, 198.51.100.20"},
		{give: one("198.51.100.20/25", ""), set: func(j *Job, _, _ *Node) { j.State = "cutover" }, want: "the cutover has started or is over"},
		{give: one("198.51.100.20/25", ""), set: func(j *Job, _, _ *Node) { j.State = "done" }, want: "the cutover has started or is over"},
		{give: one("198.51.100.20/25", ""), set: func(j *Job, _, _ *Node) { j.busy = "the new VM is being made" }, want: "the new VM is being made"},
		{give: one("198.51.100.20/25", ""), set: func(j *Job, _, _ *Node) { j.Params["adapt"] = "off" }, want: "leaves the copied system as it is"},
		{give: one("198.51.100.44/25", ""), want: "card 1: 198.51.100.44 is the new address of other as well"},
		{give: one("198.51.100.44/25", ""), set: func(j *Job, _, _ *Node) { j.Destination = "b" }, want: "=198.51.100.44/25  []"},
	} {
		m.Jobs["o"] = &Job{ID: "o", Name: "other", Destination: "a", State: "synced", NewAddrs: []CardAddress{{Address: "198.51.100.44/25"}}}
		j, _, _ := moving(m, "n", x.set)
		j.OtherNet = []OtherNet{{Card: 1}}
		err := m.setAddresses(j, x.give)
		if want, ok := strings.CutPrefix(x.want, "="); ok {
			if err != nil || len(j.NewAddrs) != 1 {
				t.Errorf("%+v: %v", x.give, err)
			} else if a := j.NewAddrs[0]; fmt.Sprint(a.Address, " ", a.Gateway, " ", a.DNS) != want || j.OtherNet != nil {
				t.Errorf("%+v: kept %+v, the hint %v, want %q", x.give, a, j.OtherNet, want)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), x.want) || j.NewAddrs != nil || j.OtherNet == nil {
			t.Errorf("%+v: %v (kept %v), want %q", x.give, err, j.NewAddrs, x.want)
		}
	}
	// A card that is not named stays as it was set.
	j, _, _ := moving(m, "n", two)
	for _, g := range [][]CardChoice{one("198.51.100.20/25", ""), {{Card: 2, CardAddress: CardAddress{Address: "198.51.100.140/25"}}}} {
		if err := m.setAddresses(j, g); err != nil {
			t.Fatal(err)
		}
	}
	if len(j.NewAddrs) != 2 || j.NewAddrs[0].Address != "198.51.100.20/25" || j.NewAddrs[1].Address != "198.51.100.140/25" {
		t.Fatalf("kept: %+v", j.NewAddrs)
	}
	if want := "card 1: 198.51.100.20/25 instead of 192.0.2.10, gateway 198.51.100.1; card 2: 198.51.100.140/25 instead of 203.0.113.10"; !strings.Contains(strings.Join(j.Log, "\n"), want) {
		t.Fatalf("the record: %q", j.Log)
	}
}

// What the adaptation is told: the address, what it takes the place of, and the
// router of the new VM's own network where nobody gave one.
func TestAChosenAddressReachesTheAdaptation(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	defer m.mu.Unlock()
	opt := func(j *Job, rcv *Node, test bool) string {
		o := map[string]string{}
		m.adaptOptions(j, m.Nodes[j.SourceNode], rcv, o, test)
		return o["card_addrs"]
	}
	give := func(a CardAddress, set func(j *Job, src, rcv *Node)) (*Job, *Node) {
		j, _, rcv := moving(m, "n", set)
		if err := m.setAddresses(j, []CardChoice{{Card: 1, CardAddress: a}}); err != nil {
			t.Fatal(err)
		}
		return j, rcv
	}
	full := CardAddress{Address: "198.51.100.20/25", Gateway: "198.51.100.2", DNS: []string{"198.51.100.53", "203.0.113.53"}}
	j, rcv := give(full, nil)
	if got, want := opt(j, rcv, false), `[{"ip":"198.51.100.20","cidr":"198.51.100.0/25","gw":"198.51.100.2","set":true,"dns":"198.51.100.53 203.0.113.53","was":"192.0.2.10"}]`; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if got := opt(j, rcv, true); got != "" {
		t.Fatalf("a test copy: %s", got)
	}
	rcv.Knows = nil
	if got := opt(j, rcv, false); got != "" {
		t.Fatalf("an older boot image would only say it: %s", got)
	}
	if v := m.addressViews(j)[0]; !v.OlderImage || v.NotSet != "" {
		t.Fatalf("that is seen before the cutover: %+v", v)
	}
	j, rcv = give(CardAddress{Address: "198.51.100.20"}, nil)
	if got := opt(j, rcv, false); !strings.Contains(got, `"cidr":"198.51.100.0/25","gw":"198.51.100.1"`) {
		t.Fatalf("the router of the new VM's network: %s", got)
	}
	j, rcv = give(CardAddress{Address: "203.0.113.20/24"}, nil)
	if got := opt(j, rcv, false); strings.Contains(got, `"gw"`) {
		t.Fatalf("a router of another network: %s", got)
	}
	if v := m.addressViews(j)[0]; !v.Outside || v.Network != "198.51.100.0/25" {
		t.Fatalf("the card is on another network than its new address: %+v", v)
	}
	j, rcv = give(full, func(_ *Job, src, _ *Node) { src.Machine.BootImage = true })
	if got := opt(j, rcv, false); strings.Contains(got, `"was"`) {
		t.Fatalf("a source on the boot image has the image's address: %s", got)
	}
	j, rcv = give(CardAddress{}, nil)
	if got := opt(j, rcv, false); got != "" {
		t.Fatalf("as on the source: %s", got)
	}
}

// The card in a tenant's subnet: SCP gives it the address, which has to lie there.
func TestAChosenAddressInATenantsSubnet(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	nets := []scp.Network{{Kind: "vpc", SubnetID: "sub-1", SubnetName: "app", VPCName: "one", CIDR: "203.0.113.0/24", Gateway: "203.0.113.1"}}
	m.scpc.mu.Lock()
	m.scpc.entry("scp-a").places = map[string]*scpPlace{placeKey("t1", "p1"): {Networks: nets}}
	m.scpc.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	j, _, rcv := moving(m, "n", func(j *Job, _, _ *Node) {
		j.Target = &Target{SCP: "scp-a", Tenant: "t1", Pool: "p1", Cards: []CardTarget{{Network: netRef(nets[0])}}}
	})
	before := j.Target
	set := func(a CardAddress) error { return m.setAddresses(j, []CardChoice{{Card: 1, CardAddress: a}}) }
	for a, want := range map[string]string{"198.51.100.20/25": "198.51.100.20 is not in the subnet it goes to, 203.0.113.0/24", "203.0.113.20/24 203.0.113.9": "the gateway of the subnet 203.0.113.0/24 is 203.0.113.1"} {
		ip, gw, _ := strings.Cut(a, " ")
		if err := set(CardAddress{Address: ip, Gateway: gw}); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", a, err)
		}
	}
	if err := set(CardAddress{Address: "203.0.113.20", DNS: []string{"203.0.113.53"}}); err != nil {
		t.Fatal(err)
	}
	if j.Target.Cards[0].IP != "203.0.113.20" || before.Cards[0].IP != "" || j.NewAddrs[0].Address != "" {
		t.Fatalf("the target has it, and a wave's own is not changed: %+v, %+v, %+v", j.Target.Cards, before.Cards, j.NewAddrs)
	}
	o := map[string]string{}
	m.adaptOptions(j, m.Nodes[j.SourceNode], rcv, o, false)
	if want := `[{"ip":"203.0.113.20","cidr":"203.0.113.0/24","gw":"203.0.113.1","set":true,"dns":"203.0.113.53","was":"192.0.2.10","tenant":true}]`; o["card_addrs"] != want {
		t.Fatalf("got  %s\nwant %s", o["card_addrs"], want)
	}
	if v := m.addressViews(j)[0]; !v.Tenant || v.Address != "203.0.113.20/24" || v.Network != "203.0.113.0/24" || v.Outside {
		t.Fatalf("shown: %+v", v)
	}
	// Who answers for it where the copy runs is not in the tenant's subnet.
	if own, others, _ := m.addrSort(j, addrlook.Result{Verdict: addrlook.Answered, Found: []addrlook.Found{{Item: addrlook.Item{IP: "203.0.113.20"}, MAC: otherMAC}}}, m.Nodes[j.SourceNode]); len(own) != 0 || len(others) != 1 {
		t.Fatalf("held for %+v (%+v)", own, others)
	}
	// After the copy the platform gives it, or its tools set it: it is not missing.
	j.Passes = append(j.Passes, Pass{Final: true, Finalize: "[finalize] RESULT addrs=192.0.2.10\n"})
	if ips, why := m.addrNotSet(j); ips != nil {
		t.Fatalf("called not set: %v, %s", ips, why)
	}
	if err := set(CardAddress{}); err != nil || j.Target.Cards[0].IP != "" {
		t.Fatalf("taken back: %v, %+v", err, j.Target.Cards)
	}
}

// SCP refuses an address that another VM of the subnet has when it hands the new VM over, with
// the source off by then: two machines do not get one there either.
func TestAnAddressInATenantsSubnetIsGivenOnce(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	app := scp.Network{Kind: "vpc", SubnetID: "sub-1", SubnetName: "app", VPCName: "one", CIDR: "203.0.113.0/24", Gateway: "203.0.113.1"}
	other := app // another customer's, with the same addresses
	other.SubnetID = "sub-2"
	m.scpc.mu.Lock()
	m.scpc.entry("scp-a").places = map[string]*scpPlace{placeKey("t1", "p1"): {Networks: []scp.Network{app, other}}}
	m.scpc.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	goes := func(name string, n scp.Network) *Job {
		j, _, _ := moving(m, name, func(j *Job, _, _ *Node) {
			j.Target = &Target{SCP: "scp-a", Tenant: "t1", Pool: "p1", Cards: []CardTarget{{Network: netRef(n)}}}
		})
		return j
	}
	first, second, elsewhere := goes("first", app), goes("second", app), goes("elsewhere", other)
	set := func(j *Job, a string) error {
		return m.setAddresses(j, []CardChoice{{Card: 1, CardAddress: CardAddress{Address: a}}})
	}
	for _, x := range []struct {
		j       *Job
		a, want string
	}{
		{first, "203.0.113.20", ""},
		{first, "203.0.113.20", ""}, // its own
		{elsewhere, "203.0.113.20", ""},
		{second, "203.0.113.20", "card 1: 203.0.113.20 is the new address of " + first.Name + " as well, on the same network"},
		{second, "203.0.113.21", ""},
		{first, "", ""},
		{second, "203.0.113.20", ""},
	} {
		said := ""
		if err := set(x.j, x.a); err != nil {
			said = err.Error()
		}
		if said != x.want {
			t.Errorf("%s for %s: %q, want %q", x.a, x.j.Name, said, x.want)
		}
	}
}

// A machine with a second card for backups has one default gateway. Every subnet of a tenant has
// one, and so has a network that a person names one for: the second card gets none all the same.
func TestOneDefaultGatewayStaysOne(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	nets := []scp.Network{{Kind: "vpc", SubnetID: "sub-1", SubnetName: "app", VPCName: "one", CIDR: "203.0.113.0/24", Gateway: "203.0.113.1"},
		{Kind: "vpc", SubnetID: "sub-2", SubnetName: "backup", VPCName: "one", CIDR: "10.20.0.0/24", Gateway: "10.20.0.1"}}
	m.scpc.mu.Lock()
	m.scpc.entry("scp-a").places = map[string]*scpPlace{placeKey("t1", "p1"): {Networks: nets}}
	m.scpc.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	app, bak := CardAddress{Address: "203.0.113.20/24", Gateway: "203.0.113.1"}, CardAddress{Address: "10.20.0.20/24", Gateway: "10.20.0.1"}
	for _, x := range []struct {
		name     string
		gw1, gw2 string // on the source
		tenant   bool
		a1, a2   CardAddress
		more     func(mc *inventory.Machine)
		want     string // per card: the card that has it instead
		sheet    string
	}{
		{"a tenant's subnets", "192.0.2.1", "", true, app, bak, nil, "0 1", "203.0.113.1|"},
		{"the second card has it", "", "10.99.0.1", true, app, bak, nil, "2 0", "|10.20.0.1"},
		{"networks of the platform", "192.0.2.1", "", false, app, bak, nil, "0 1", "203.0.113.1|"},
		{"the first card stays as it is", "192.0.2.1", "", false, CardAddress{}, bak, nil, "0 1", "|"},
		{"both have one", "192.0.2.1", "10.99.0.1", true, app, bak, nil, "0 0", "203.0.113.1|10.20.0.1"},
		{"none has one", "", "", true, app, bak, nil, "0 0", "203.0.113.1|10.20.0.1"},
		{"no gateway is named for the card that had it", "192.0.2.1", "", false, CardAddress{Address: "203.0.113.20/24"}, bak, nil, "0 0", "|10.20.0.1"},
		{"the same, and the old one is in its new network", "192.0.2.1", "", false, CardAddress{Address: "192.0.2.20/24"}, bak, nil, "0 1", "|"},
		{"the first card has it in a VLAN", "10.10.0.1", "", true, app, bak, func(mc *inventory.Machine) {
			mc.NICs[0].Addrs = append(mc.NICs[0].Addrs, "10.10.0.5/24")
			mc.NICs[0].Within = &inventory.Within{Tagged: "10", On: map[string]int{"10.10.0.5": 10}}
		}, "1 1", "|"},
		{"what the boot image has on the source says nothing", "192.0.2.1", "", true, app, bak, func(mc *inventory.Machine) { mc.BootImage = true }, "0 0", "203.0.113.1|10.20.0.1"},
	} {
		j, _, rcv := moving(m, "n", func(j *Job, src, _ *Node) {
			mc := src.Machine
			mc.NICs = append(mc.NICs[:1:1], inventory.NIC{Name: "eth1", MAC: "52:54:00:00:00:99", Addrs: []string{"10.99.0.10/24"}})
			mc.NICs[0].Gateway, mc.NICs[1].Gateway = x.gw1, x.gw2
			if x.more != nil {
				x.more(mc)
			}
			j.VM.MACs, j.Spec.NICs = []string{newVMMAC, "02:00:00:00:00:98"}, make([]dest.NICSpec, 2)
			if x.tenant {
				j.Target = &Target{SCP: "scp-a", Tenant: "t1", Pool: "p1", Cards: []CardTarget{{Network: netRef(nets[0])}, {Network: netRef(nets[1])}}}
			}
		})
		if err := m.setAddresses(j, []CardChoice{{Card: 1, CardAddress: x.a1}, {Card: 2, CardAddress: x.a2}}); err != nil {
			t.Fatalf("%s: %v", x.name, err)
		}
		v := m.addressViews(j)
		if got := fmt.Sprintf("%d %d", v[0].GatewayCard, v[1].GatewayCard); got != x.want {
			t.Errorf("%s: shown %s, not %s", x.name, got, x.want)
		}
		if v[1].Gateway != x.a2.Gateway {
			t.Errorf("%s: what was typed is gone: %+v", x.name, v[1])
		}
		if h := m.handoffOf(j).New.Cards; len(h) != 2 || h[0].ChosenGW+"|"+h[1].ChosenGW != x.sheet {
			t.Errorf("%s: the sheet: %+v", x.name, h)
		}
		if said := m.addressWords(j); strings.HasSuffix(said, ", no default gateway: it stays at card 1, as on the source") != (x.want[2:] == "1") {
			t.Errorf("%s: the record: %s", x.name, said)
		}
		// The adaptation is told both: it goes by the files, and the router is for the card's own routes.
		o := map[string]string{}
		m.adaptOptions(j, m.Nodes[j.SourceNode], rcv, o, false)
		if !strings.Contains(o["card_addrs"], `"gw":"10.20.0.1","set":true`) {
			t.Errorf("%s: the adaptation: %s", x.name, o["card_addrs"])
		}
	}
}

func newAddrLog(more ...string) string {
	return addrLog("clear 198.51.100.20#0=-") + "[finalize] RESULT new-addrs=192.0.2.10=198.51.100.20\n[finalize] RESULT addrs=198.51.100.20\n" + strings.Join(more, "\n")
}

func chose(j *Job, _ *Node) {
	j.VM.MACs = []string{newVMMAC}
	j.NewAddrs = []CardAddress{{Address: "198.51.100.20/25", Gateway: "198.51.100.1"}}
}

// After the cutover the new VM is looked for at its new address. The source may stay
// on: the two do not share one.
func TestACutoverToAnotherAddress(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	setDial(t, map[string]string{"198.51.100.20:22": "accepted"})
	j, _, _ := c.jobLog("n", "linux", newAddrLog("[finalize] RESULT old-addr-in=/etc/hosts|/etc/shop/shop.conf"), chose)
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.State != "done" || j.NetApart != "address" {
		t.Fatalf("state %s (%s), apart %q", j.State, j.Detail, j.NetApart)
	}
	if addr, why, _ := m.answerAddr(j); addr != "198.51.100.20" {
		t.Fatalf("looks at %q (%s)", addr, why)
	}
	rowIs(t, j, rowCards, rowDone, "its network settings have the new address 198.51.100.20")
	log := strings.Join(j.Log, "\n")
	if !strings.Contains(log, "files on the new VM still name an address that it does not have: /etc/hosts, /etc/shop/shop.conf. Change them where a program uses it") {
		t.Fatalf("the files are not named: %s", log)
	}
	if strings.Contains(log, "the source's own network was not visible") {
		t.Fatalf("it did not look for the source: %s", log)
	}
	if e := m.elsewhere(j); e != "" {
		t.Fatalf("said to be in the wrong network: %s", e)
	}
	if g := m.goneAddrs(j, []string{"198.51.100.20"}); len(g) != 0 {
		t.Fatalf("missing: %v", g)
	}
	// The new system says what it has.
	reports := func(ip string) {
		m.vmAddrsIn(j, []VMAddr{{MAC: newVMMAC, Addrs: []string{ip}, From: "guest", At: time.Now()}})
		m.checkAddrsSaid(j)
	}
	reports("198.51.100.20")
	rowIs(t, j, rowCards, rowChecked, "every IP address it was to have: 198.51.100.20")
	reports("192.0.2.10")
	rowIs(t, j, rowCards, rowLook, "and not its new address 198.51.100.20. Set it on the new VM's console")
	// The hand-over sheet and the report have both.
	reports("198.51.100.20")
	h := m.handoffOf(j)
	if c := h.New.Cards[0]; c.Chosen != "198.51.100.20/25" || c.ChosenGW != "198.51.100.1" || strings.Join(c.Addrs, " ") != "198.51.100.20" || h.Source.Cards[0].Addrs[0] == c.Addrs[0] {
		t.Fatalf("the sheet: %+v from %+v", c, h.Source.Cards)
	}
}

// Nobody answers at the new address. It is something to look at only where the manager
// is known to reach that network: the new VM talked with it from there, and the source
// answered it before.
func TestNoAnswerAtTheNewAddress(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	for _, x := range []struct {
		what   string
		before string // what the source did before the cutover
		net    string // the new VM's network while it was copied to
		from   string // where it talked with the manager from
		state  string
		want   string
	}{
		{"the way is known", "accepted", "198.51.100.77/25", "198.51.100.77", rowLook, "Open its console: look whether its network card has this address"},
		{"it was copied to in another network", "accepted", "203.0.113.77/24", "203.0.113.77", rowUnknown, "The manager may have no way to that network"},
		{"it talked through another of its cards", "accepted", "198.51.100.77/25", "203.0.113.77", rowUnknown, "The manager may have no way to that network"},
		{"the source did not answer either", "none", "198.51.100.77/25", "198.51.100.77", rowUnknown, "The manager may have no way to that network"},
	} {
		j, _, rcv := c.jobLog("n", "linux", newAddrLog(), chose)
		m.mu.Lock()
		rcv.Nets, rcv.Remote = []CardNet{{MAC: newVMMAC, Addr: x.net}}, x.from
		m.Nodes[rcv.ID], j.Receiver = rcv, rcv.ID
		j.AnswerBefore = &AnswerLook{Addr: "192.0.2.10", Port: 22, How: x.before, At: time.Now().Add(-10 * time.Minute).UTC()}
		none := AnswerLook{Addr: "198.51.100.20", How: "none", At: time.Now().UTC()}
		m.answerSaid(j, none, 1)
		rowIs(t, j, rowAnswers, rowUnknown, "no answer yet")
		j.Check.Looks = len(answerAt)
		m.answerSaid(j, none, len(answerAt))
		rowIs(t, j, rowAnswers, x.state, "the new VM does not answer at its new address 198.51.100.20")
		rowIs(t, j, rowAnswers, x.state, x.want)
		m.mu.Unlock()
	}
}

// The address that was chosen is in a network that this manager does not reach. The new VM
// has another card, which it named itself: an answer there says as well that it serves. One
// that the source had, too, is not asked: the source may have it still.
func TestAnotherAddressOfTheNewVMAnswers(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	old := answerDial
	t.Cleanup(func() { m.mu.Lock(); answerDial = old; m.mu.Unlock() })
	for _, x := range []struct {
		what, state, want string
		guest             []string
		opens             string
	}{
		{"the other card answers", rowChecked, "198.51.100.20, which it has too, did not answer: the manager may have no way to that network", []string{"198.51.100.20", "203.0.113.46", "192.0.2.10"}, "203.0.113.46"},
		{"the chosen one answers", rowChecked, "198.51.100.20 accepted connections on ports 22", []string{"203.0.113.46", "198.51.100.20"}, "198.51.100.20 203.0.113.46"},
		{"the source's address is not asked", rowUnknown, "no answer yet: 198.51.100.20 did not answer", []string{"198.51.100.20", "192.0.2.10"}, "192.0.2.10"},
		{"the chosen one is not on the machine", rowUnknown, "did not answer", []string{"203.0.113.46"}, ""},
	} {
		j, _, _ := c.jobLog("n", "linux", newAddrLog(), chose)
		var amu sync.Mutex
		asked := map[string]int{}
		look := func(n int) (row CheckRow) {
			quiet("offLook")
			m.mu.Lock()
			defer m.mu.Unlock()
			answerDial = func(a string, port int, _ time.Duration) error {
				amu.Lock()
				asked[a]++
				amu.Unlock()
				if strings.Contains(" "+x.opens+" ", " "+a+" ") && port != offLookNobody {
					return nil
				}
				return errors.New("no route")
			}
			j.VMAddrs = []VMAddr{{Addrs: x.guest, From: "guest"}}
			j.AnswerBefore = &AnswerLook{Addr: "192.0.2.10", Port: 22, How: "accepted", Open: []AnswerPort{{Port: 22}, {Port: 8080}}, At: time.Now().Add(-10 * time.Minute).UTC()}
			j.Check.Looks = n
			m.answerLookStart(j, time.Now())
			for i := 0; i < 400 && j.checkLooking; i++ {
				m.mu.Unlock()
				time.Sleep(5 * time.Millisecond)
				m.mu.Lock()
			}
			if r := j.Check.row(rowAnswers); r != nil {
				row = *r
			}
			return row
		}
		r := look(0)
		if r.State != x.state || !strings.Contains(r.Text, x.want) {
			t.Errorf("%s: %s, %q; want %s, %q", x.what, r.State, r.Text, x.state, x.want)
		}
		if x.state == rowChecked && (!strings.Contains(r.Text, "every port on which the source accepted") || strings.Contains(r.Text, "which it has too") != (x.opens == "203.0.113.46")) {
			t.Errorf("%s: %s", x.what, r.Text)
		}
		amu.Lock()
		if n := asked["192.0.2.10"]; n > 0 {
			t.Errorf("%s: the source's own address was asked %d times", x.what, n)
		}
		amu.Unlock()
	}
}

// What the source had is found on the new VM: every address of the card that got
// another one became that one, and the other card's stay.
func TestWhichAddressTookItsPlace(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	j, src, _ := c.jobLog("n", "linux", newAddrLog(), func(j *Job, src *Node) {
		chose(j, src)
		j.VM.MACs, j.Spec.NICs = []string{newVMMAC, newVMMAC2}, make([]dest.NICSpec, 2)
		src.Machine.NICs = []inventory.NIC{{Name: "a", MAC: srcMAC, Addrs: []string{"192.0.2.10/24", "192.0.2.11/24"}}, {Name: "b", MAC: otherMAC, Addrs: []string{"203.0.113.5/24"}}}
	})
	m.mu.Lock()
	for old, want := range map[string]string{"192.0.2.10": "198.51.100.20", "192.0.2.11": "198.51.100.20", "203.0.113.5": "", "192.0.2.99": ""} {
		if got := m.newFor(j, old); got != want {
			t.Errorf("%s became %q, want %q", old, got, want)
		}
	}
	if got := m.renewed(j, jobMachine(j, src.Machine).NICs[0].Addrs); !reflect.DeepEqual(got, []string{"198.51.100.20"}) {
		t.Errorf("one address in the place of two: %q", got)
	}
	if j.NetApart == "address" {
		t.Error("the other card kept its address")
	}
	m.mu.Unlock()
	// On the same network the card's further address stays: the source, still on, has it too.
	same, src, _ := c.jobLog("same", "linux", addrLog("clear 192.0.2.30#0=-")+"[finalize] RESULT new-addrs=192.0.2.10=192.0.2.30\n[finalize] RESULT addrs=192.0.2.30 192.0.2.11\n", func(j *Job, src *Node) {
		j.VM.MACs, j.NewAddrs = []string{newVMMAC}, []CardAddress{{Address: "192.0.2.30/24"}}
		src.Machine.NICs = []inventory.NIC{{Name: "a", MAC: srcMAC, Addrs: []string{"192.0.2.10/24", "192.0.2.11/24"}}}
	})
	m.mu.Lock()
	defer m.mu.Unlock()
	if got := m.renewed(same, jobMachine(same, src.Machine).NICs[0].Addrs); !reflect.DeepEqual(got, []string{"192.0.2.30", "192.0.2.11/24"}) || same.NetApart == "address" {
		t.Errorf("a further address in the same network: %q, apart: %q", got, same.NetApart)
	}
}

// A source that is read through its platform may name no address. The one that a
// person gave the new VM is free there because it is new, not because the new VM is
// on the wrong network.
func TestAChosenAddressIsNotOnTheWrongNetwork(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	for log, want := range map[string]string{
		newAddrLog(): "",
		addrLog("clear 192.0.2.10#0=-") + "[finalize] RESULT addrs=192.0.2.10\n": "192.0.2.10",
	} {
		j, _, _ := c.jobLog("n", "linux", log, func(j *Job, src *Node) {
			j.VM.MACs, src.Machine.NICs[0].Addrs = []string{newVMMAC}, nil
			if want == "" {
				chose(j, src)
			}
		})
		m.mu.Lock()
		if got := m.elsewhere(j); got != want {
			t.Errorf("said to be on the wrong network with %q, want %q (apart %q)", got, want, j.NetApart)
		}
		m.mu.Unlock()
	}
}

// The report: the card's row has both addresses and says whether the new one is there,
// nobody is sent to look for the source's address, and files that still name it are an
// open point.
func TestTheReportOfAnotherAddress(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	word := func(j *Job, lang string) string {
		r, w := m.reportOf(j), reportWords[lang]
		p := &reportPage{reportView: reportViewOf(r, w), W: w}
		reportCtx{w: w, z: time.UTC}.fromTo(p)
		if len(p.Cards) != 1 {
			t.Fatalf("%d card rows", len(p.Cards))
		}
		return p.Cards[0].Word
	}
	todo := func(j *Job) string { return m.reportOf(j).ipTodo() }
	j, _, _ := c.jobLog("n", "linux", newAddrLog("[finalize] RESULT old-addr-in=/etc/hosts"), chose)
	m.mu.Lock()
	defer m.mu.Unlock()
	reports := func(ip string) {
		m.vmAddrsIn(j, []VMAddr{{MAC: newVMMAC, Addrs: []string{ip}, From: "guest", At: time.Now()}})
		m.checkAddrsSaid(j)
	}
	reports("198.51.100.20")
	if en, th := word(j, "en"), word(j, "th"); en != "New IP address, as chosen" || th != "IP ใหม่ตามที่กำหนด" {
		t.Errorf("it has the chosen address: %q, %q", en, th)
	}
	if k := todo(j); k != "" {
		t.Errorf("it has the chosen address, and there is something to do: %s", k)
	}
	r := m.reportOf(j)
	if !strings.Contains(strings.Join(r.Warnings, "\n"), "still name an address that it does not have: /etc/hosts") {
		t.Errorf("the files that name the old address: %q", r.Warnings)
	}
	if l := strings.Join(adaptLines(r), "\n"); strings.Contains(l, "new-addrs") || strings.Contains(l, "old-addr-in") {
		t.Errorf("the adaptation's own codes are shown: %s", l)
	}
	chips := fmt.Sprint((reportCtx{w: reportWords["en"], z: time.UTC}).addrChips(r))
	if !strings.Contains(chips, "198.51.100.20/25 · Gateway 198.51.100.1 · MAC "+newVMMAC) || strings.Contains(chips, "192.0.2.10") {
		t.Errorf("the address to use now: %s", chips)
	}
	reports("192.0.2.10")
	if en, th := word(j, "en"), word(j, "th"); en != "Not the chosen IP address" || th != "ไม่ใช่ IP ที่กำหนด" {
		t.Errorf("it has the source's address: %q, %q", en, th)
	}
}

// The new address is in use: the cutover waits as for the source's, says whose it is
// and what else helps.
func TestTheNewAddressIsInUse(t *testing.T) {
	c := newAddrCase(t)
	log := strings.Replace(newAddrLog(), "clear 198.51.100.20#0=-", "answered 198.51.100.20#0="+otherMAC+"@eth0", 1)
	j, _, _ := c.jobLog("n", "linux", log, chose)
	m := c.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.State != "failed" || j.SourceHold == nil || j.SourceHold.Why != "address" {
		t.Fatalf("state %s, %+v", j.State, j.SourceHold)
	}
	if l := strings.Join(j.Log, "\n"); !strings.Contains(l, "the new address of this machine is in use on the new VM's network: 198.51.100.20 answers from "+otherMAC) || strings.Contains(l, "address of the source is in use") {
		t.Fatalf("the record: %s", l)
	}
	if !strings.Contains(j.Detail, "or give this machine another address and cut over again") {
		t.Fatalf("the detail: %s", j.Detail)
	}
	was := j.NewAddrs[0]
	if err := m.setAddresses(j, []CardChoice{{Card: 1, CardAddress: CardAddress{Address: "198.51.100.21/25"}}}); err != nil {
		t.Fatalf("another one can be given while it waits: %v", err)
	}
	// The copied system still has the one before: neither a look nor a person's word starts the
	// new VM with it, and with the same one again both do.
	for _, arg := range []string{"look", ""} {
		if err := m.startByHand(j, arg); err == nil || !strings.Contains(err.Error(), "other IP settings were chosen for the new VM since its system was prepared. Cut over again: that sets them") {
			t.Errorf("start %q: %v", arg, err)
		}
	}
	if !j.SourceHold.Later {
		t.Error("the page is not told")
	}
	if err := m.setAddresses(j, []CardChoice{{Card: 1, CardAddress: CardAddress{Address: was.Address, Gateway: was.Gateway}}}); err != nil || j.SourceHold.Later {
		t.Fatalf("the first one again: %v, %+v", err, j.SourceHold)
	}
	// A cutover that waits after the switch: the system has its addresses for good.
	j.SourceHold = &SourceHold{Why: "silent"}
	if err := m.setAddresses(j, []CardChoice{{Card: 1, CardAddress: CardAddress{Address: "198.51.100.22/25"}}}); err == nil || !strings.Contains(err.Error(), "Give that cutover up first") {
		t.Errorf("after the switch: %v", err)
	}
}

// Where it could not be set the cutover goes on, and what is missing is said once,
// where people look for it.
func TestAnAddressThatWasNotSetIsSaid(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	for name, x := range map[string]struct{ log, want string }{
		"the script says why":    {"[finalize] WARN: network: the new address was not set (card 1: 198.51.100.20/25)\n[finalize] RESULT new-addrs=not-set /etc/network/interfaces has the address twice\n", "/etc/network/interfaces has the address twice"},
		"an older image is mute": {"", olderImage},
	} {
		j, _, _ := c.jobLog("n", "linux", addrLog("clear 192.0.2.10#0=-")+x.log, chose)
		m.mu.Lock()
		if j.State != "done" || j.NetApart == "address" {
			t.Errorf("%s: state %s, apart %q", name, j.State, j.NetApart)
		}
		rowIs(t, j, rowCards, rowLook, "the new address 198.51.100.20 was not set: "+x.want+". Set it on the new VM's console")
		own := 0 // the manager's own line, beside what the check afterwards found
		for _, l := range j.Log {
			if strings.HasSuffix(l, addrNotSetText([]string{"198.51.100.20"}, x.want)) {
				own++
			}
		}
		if want := map[bool]int{true: 1}[x.log == ""]; own != want {
			t.Errorf("%s: said %d times, want %d: %q", name, own, want, j.Log)
		}
		if v := m.addressViews(j)[0]; v.Set || v.NotSet != x.want {
			t.Errorf("%s: shown %+v", name, v)
		}
		if a, _, _ := m.answerAddr(j); a == "198.51.100.20" {
			t.Errorf("%s: looks for an address that nobody set", name)
		}
		// A person set it, and the new system says so.
		m.vmAddrsIn(j, []VMAddr{{MAC: newVMMAC, Addrs: []string{"198.51.100.20"}, From: "guest", At: time.Now()}})
		m.cardsRowBegin(j, time.Now())
		m.checkAddrsSaid(j)
		rowIs(t, j, rowCards, rowChecked, "its new address 198.51.100.20, which a person set there")
		m.mu.Unlock()
	}
}

// The Cut over dialog said that the cutover waits while the source's address answers, also where
// the new VM comes up with another one: it is not asked for then, and nothing waits.
func TestCheckSaysWhereNoAddressOfTheSourceIsWaitedFor(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	j, src, _ := moving(m, "n", nil)
	set := func(a string) bool {
		j.NewAddrs = []CardAddress{{Address: a}}
		return m.cutoverCheckOf(j).NewAddress
	}
	if set("") || !set("198.51.100.20/25") || !set("192.0.2.77/24") {
		t.Errorf("one address: as on the source %v, in another network %v, another one in its network %v", set(""), set("198.51.100.20/25"), set("192.0.2.77/24"))
	}
	// Of two addresses in one network the second stays, and is looked for.
	src.Machine.NICs[0].Addrs = []string{"192.0.2.10/24", "192.0.2.11/24"}
	if set("192.0.2.77/24") || !set("198.51.100.20/25") {
		t.Errorf("two addresses: one of them stays %v, none stays %v", set("192.0.2.77/24"), set("198.51.100.20/25"))
	}
	// What the check says ahead is what the look before the start goes by.
	j.State = "cutover"
	j.NewAddrs = []CardAddress{{Address: "198.51.100.20/25"}}
	if !m.apartAhead(j) {
		t.Error("not during the cutover")
	}
}

func TestAddressesAPI(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	m.mu.Lock()
	moving(m, "n", nil)
	m.mu.Unlock()
	give := func(a string) map[string]interface{} {
		return map[string]interface{}{"cards": []map[string]interface{}{{"card": 1, "address": a}}}
	}
	code, out := api(t, m, srv, "POST", "/api/jobs/n/addresses", give("198.51.100.20"))
	b, _ := json.Marshal(out["addresses"])
	if code != 200 || out["id"] != "n" || !strings.Contains(string(b), `"address":"198.51.100.20/25"`) || !strings.Contains(string(b), `"gateway":"198.51.100.1"`) || !strings.Contains(string(b), `"source_gateway":"192.0.2.1"`) {
		t.Fatalf("%d %s", code, b)
	}
	if code, out = api(t, m, srv, "GET", "/api/jobs/n", nil); code != 200 || fmt.Sprint(out["addresses"]) == "<nil>" {
		t.Fatalf("GET: %d %v", code, out["addresses"])
	}
	if code, out = api(t, m, srv, "GET", "/api/jobs/n/cutover-check", nil); code != 200 || !strings.Contains(fmt.Sprint(out["addresses"]), "198.51.100.20/25") {
		t.Fatalf("the check before the cutover: %d %v", code, out["addresses"])
	}
	if code, _ = api(t, m, srv, "POST", "/api/jobs/n/addresses", give("shop")); code != 400 {
		t.Fatalf("a bad address: %d", code)
	}
	if code, _ = api(t, m, srv, "POST", "/api/jobs/none/addresses", give("198.51.100.20")); code != 404 {
		t.Fatalf("no such machine: %d", code)
	}
	if code, _ = api(t, m, srv, "GET", "/api/jobs/n/addresses", nil); code != 405 {
		t.Fatalf("GET of the setting: %d", code)
	}
}
