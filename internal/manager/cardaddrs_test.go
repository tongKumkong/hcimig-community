package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/scp"
	"hcimig/internal/transfer"
)

// The adaptation is told which address the new VM's card has in its
// tenant's subnet (the lab, 2026-12-14: a Windows got the source's back).
func TestCardAddrs(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	nets := []scp.Network{
		{Kind: "vpc", SubnetID: "sub-1", SubnetName: "app", VPCName: "one", CIDR: "198.51.100.0/24", Gateway: "198.51.100.1", DHCP: true},
		{Kind: "classic", SwitchID: "sw-1", SwitchName: "old"},
	}
	m.scpc.mu.Lock()
	m.scpc.entry("scp-a").places = map[string]*scpPlace{placeKey("t1", "p1"): {Networks: nets}}
	m.scpc.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	job := func(cards ...CardTarget) *Job {
		return &Job{ID: "x", Params: map[string]string{}, Target: &Target{SCP: "scp-a", Tenant: "t1", Pool: "p1", Cards: cards}}
	}
	opt := func(j *Job, test bool) string {
		o := map[string]string{}
		m.adaptOptions(j, nil, nil, o, test)
		return o["card_addrs"]
	}
	vpc := netRef(nets[0])
	if got, want := opt(job(CardTarget{Network: vpc, IP: "198.51.100.23"}, CardTarget{Network: netRef(nets[1])}), false),
		`[{"ip":"198.51.100.23","cidr":"198.51.100.0/24","gw":"198.51.100.1","dhcp":true},{}]`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	if got := opt(job(CardTarget{Network: vpc}), false); got != `[{"cidr":"198.51.100.0/24","gw":"198.51.100.1","dhcp":true}]` {
		t.Fatalf("no address chosen: %s", got)
	}
	if got := opt(job(CardTarget{Network: netRef(nets[1])}), false); got != "" {
		t.Fatalf("a classic switch only: %s", got)
	}
	if got := opt(job(CardTarget{Network: vpc, IP: "198.51.100.23"}), true); got != "" {
		t.Fatalf("a test copy is given no addresses: %s", got)
	}
	if got := opt(&Job{ID: "y", Params: map[string]string{}}, false); got != "" {
		t.Fatalf("no SCP target: %s", got)
	}
}

// The look is made on the network the copy runs on; a new VM that goes to
// a tenant's subnet never meets who answers there (the lab, 2026-12-15: a
// Windows was held for its own old address).
func TestAnAddressOutsideTheTenantsSubnetDoesNotHoldTheCutover(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	nets := []scp.Network{
		{Kind: "vpc", SubnetID: "sub-1", SubnetName: "app", VPCName: "one", CIDR: "198.51.100.0/24", Gateway: "198.51.100.1", DHCP: true},
		{Kind: "vpc", SubnetID: "sub-2", SubnetName: "same", VPCName: "two", CIDR: "192.0.2.0/24", Gateway: "192.0.2.1"},
		{Kind: "classic", SwitchID: "sw-1", SwitchName: "old"},
	}
	m.scpc.mu.Lock()
	m.scpc.entry("scp-a").places = map[string]*scpPlace{placeKey("t1", "p1"): {Networks: nets}}
	m.scpc.mu.Unlock()
	answered := addrLog("answered 192.0.2.10#0=" + srcMAC + "@eth0")
	for _, x := range []struct {
		name  string
		cards []CardTarget
		held  bool
	}{
		{"elsewhere", []CardTarget{{Network: netRef(nets[0]), IP: "198.51.100.24"}}, false},
		{"inside", []CardTarget{{Network: netRef(nets[1])}}, true},
		{"classic", []CardTarget{{Network: netRef(nets[0])}, {Network: netRef(nets[2])}}, true},
		{"unknown", []CardTarget{{Network: "vpc:gone"}}, true},
		{"noscp", nil, true},
	} {
		j, src, rcv := c.job(x.name, "windows", "clear 192.0.2.10#0=-", nil)
		m.mu.Lock()
		j.SourceHold, j.State, j.Log = nil, "cutover", nil
		if x.cards != nil {
			j.Target = &Target{SCP: "scp-a", Tenant: "t1", Pool: "p1", Cards: x.cards}
		}
		p := &j.Passes[len(j.Passes)-1]
		p.Finalize = answered
		held := m.addrCheck(j, p, src)
		said := strings.Contains(strings.Join(j.Log, "\n"), "does not contain this address")
		if held != x.held || said == x.held {
			t.Errorf("%s: held %v, want %v: %v", x.name, held, x.held, j.Log)
		}
		// One that an older release held: "Look again" lets it go on.
		j.addrClear, j.Log = false, nil
		j.SourceHold = &SourceHold{Why: "address", Looking: "l1"}
		rcv.Status, _ = json.Marshal(transfer.Status{Phase: "finalized", AddrLook: &transfer.AddrLook{ID: "l1", Result: "answered 192.0.2.10#0=" + srcMAC + "@eth0", At: time.Now()}})
		m.addrLookStatus(rcv)
		if j.addrClear == x.held {
			t.Errorf("%s: looked again, goes on %v: %v", x.name, j.addrClear, j.Log)
		}
		m.mu.Unlock()
		if !x.held { // the cutover goes on beside the test: let it end
			for i := 0; ; i++ {
				m.mu.Lock()
				done := j.State == "done"
				m.mu.Unlock()
				if done {
					break
				}
				if i == 400 {
					t.Fatalf("%s: the cutover did not go on", x.name)
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
	}
}
