package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// The new VM has one card for each card the source works with, everything that
// pairs the two sees the same list, and what is left out is said.
func TestCardsOfTheNewVM(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	machine := func(name string) *inventory.Machine {
		return &inventory.Machine{Hostname: name, Platform: "linux", OS: "Debian GNU/Linux 12", Firmware: "bios", CPUs: 2, MemoryMB: 4096,
			Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true, Bootable: true}},
			NICs: []inventory.NIC{{Name: "eno1", MAC: "02:00:00:00:00:01", Left: "no cable in it and no address"}, {Name: "eno2", MAC: "02:00:00:00:00:02", Addrs: []string{"192.0.2.10/24"}},
				{Name: "eno3", MAC: "02:00:00:00:00:02", Left: "another port of bond0"}, {Name: "eno4", MAC: "02:00:00:00:00:04"}}}
	}
	job := func(name string, in Job) (*Job, *Node, error) {
		n, err := m.register(&RegisterReq{Kind: "agent", Name: name, Machine: machine(name)}, "192.0.2.10")
		if err != nil {
			t.Fatal(err)
		}
		in.SourceNode, in.KeepMAC = n.ID, true
		j, err := m.CreateJob(&in)
		return j, n, err
	}
	macs := func(j *Job) (out []string) {
		for _, n := range j.Spec.NICs {
			out = append(out, n.MAC)
		}
		return
	}
	j, n, err := job("srv1", Job{})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(macs(j), ","); got != "02:00:00:00:00:02,02:00:00:00:00:04" {
		t.Errorf("cards of the new VM: %s", got)
	}
	if log := strings.Join(j.Log, "\n"); !strings.Contains(log, "gets 2 network card(s), for those of the source's 4 that it works with: eno2, eno4. None for: eno1 (no cable in it and no address), eno3 (another port of bond0).") {
		t.Errorf("not said:\n%s", log)
	}
	m.mu.Lock()
	o := map[string]string{}
	m.adaptOptions(j, n, nil, o, false)
	m.cutoverBegins(j)
	addrs, _ := m.srcCardAddrs(j, jobMachine(j, n.Machine))
	m.mu.Unlock()
	if o[transfer.OptCardsLeft] != `["02:00:00:00:00:01 eno1","02:00:00:00:00:02 eno3"]` {
		t.Errorf("the adaptation is told %q", o[transfer.OptCardsLeft])
	}
	if len(addrs) != 2 || len(addrs[0]) != 1 || addrs[0][0] != "192.0.2.10/24" || len(addrs[1]) != 0 {
		t.Errorf("addresses card by card: %v", addrs)
	}
	// By the cutover a card that was left out has another name, a VPN's adapter
	// has come, first in the list, and a cable is out: the others are paired as
	// before, here and in the adaptation.
	later := machine("srv1")
	later.NICs[0].Name = "lan1"
	came := append([]inventory.NIC{{Name: "vpn0", MAC: "02:00:00:00:00:09", Left: "not a card of the machine"}}, later.NICs...)
	unplugged := machine("srv1").NICs
	unplugged[3].Left = "no cable in it and no address"
	for what, nics := range map[string][]inventory.NIC{"renamed": later.NICs, "renamed, and one more": came, "a cable is out": unplugged} {
		mc := *later
		mc.NICs = nics
		var left []string
		m.mu.Lock()
		n.Machine, o = &mc, map[string]string{}
		m.adaptOptions(j, n, nil, o, false)
		here := jobMachine(j, &mc).NICs
		m.mu.Unlock()
		if err := json.Unmarshal([]byte(o[transfer.OptCardsLeft]), &left); err != nil {
			t.Fatal(err)
		}
		for where, l := range map[string][]inventory.NIC{"manager": here, "adaptation": mc.WithoutCards(left).NICs} {
			if len(l) != 2 || l[0].Name != "eno2" || l[1].Name != "eno4" {
				t.Errorf("%s, %s: the new VM's cards are paired with %+v", what, where, l)
			}
		}
	}
	n.Machine = machine("srv1")
	// A person's choice, for any source: a card added, another left out.
	if j, _, err = job("srv2", Job{Cards: []string{"eno1", "02:00:00:00:00:02 eno2"}}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(macs(j), ","); got != "02:00:00:00:00:01,02:00:00:00:00:02" || !strings.Contains(strings.Join(j.Log, "\n"), "as chosen, the new VM gets 2 network card(s) for the source's 4: eno1, eno2. None for: eno3, eno4") {
		t.Errorf("chosen: %s\n%s", got, strings.Join(j.Log, "\n"))
	}
	if _, _, err = job("srv3", Job{Cards: []string{"eth9"}}); err == nil || !strings.Contains(err.Error(), `no network card "eth9" (it has: eno1, eno2, eno3, eno4)`) {
		t.Errorf("a card the source does not have: %v", err)
	}
	// Networks are paired with cards by their place.
	n.Origin = &Origin{Networks: []string{"A", "B", "C", "D"}}
	if got := cardNets(&Job{CardsLeft: []string{"02:00:00:00:00:01 eno1", "02:00:00:00:00:02 eno3"}}, n, n.Origin).Networks; strings.Join(got, ",") != "B,D" {
		t.Errorf("networks of the cards: %v", got)
	}
	// A reader that says nothing of its cards: every one, and nothing said.
	mc := machine("srv4")
	for i := range mc.NICs {
		mc.NICs[i].Left = ""
	}
	old, _ := m.register(&RegisterReq{Kind: "agent", Name: "srv4", Machine: mc}, "192.0.2.10")
	if j, err = m.CreateJob(&Job{SourceNode: old.ID}); err != nil || len(j.Spec.NICs) != 4 || j.CardsLeft != nil || strings.Contains(strings.Join(j.Log, "\n"), "network card(s)") {
		t.Errorf("an older agent: %v %+v", err, j)
	}
}

// Sangfor's rule for Windows after a migration: cards times cores not above
// the memory in GB. Said before the copy, with the numbers; it stops nothing.
func TestCardsTimesCoresOfWindows(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	dest.Register("rule-test", func(map[string]string) (dest.Driver, error) { return dest.New("manual", nil) })
	m.mu.Lock()
	m.Dests["site-a"] = &Destination{Name: "site-a", Driver: "rule-test"}
	m.mu.Unlock()
	for i, c := range []struct {
		os, to    string
		cards, gb int
		said      bool
	}{
		{"Windows Server 2019 Standard", "site-a", 4, 24, true}, {"Windows Server 2019 Standard", "site-a", 3, 24, false},
		{"Debian GNU/Linux 12", "site-a", 4, 24, false}, {"Windows Server 2019 Standard", "manual", 4, 24, false},
	} {
		mc := &inventory.Machine{Hostname: fmt.Sprint("srv", i), Platform: "vmware", OS: c.os, Firmware: "bios", CPUs: 8, MemoryMB: int64(c.gb) << 10,
			Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true, Bootable: true}}}
		for k := 0; k < c.cards; k++ {
			mc.NICs = append(mc.NICs, inventory.NIC{Name: fmt.Sprint("nic", k), MAC: fmt.Sprintf("02:00:00:00:%02x:%02x", i, k)})
		}
		n, err := m.register(&RegisterReq{Kind: "agent", Name: mc.Hostname, Machine: mc}, "192.0.2.10")
		if err != nil {
			t.Fatal(err)
		}
		j, err := m.CreateJob(&Job{SourceNode: n.ID, Destination: c.to})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(strings.Join(j.Log, "\n"), "preflight: Sangfor's rule for Windows is not more network cards times cores than GB of memory (4 x 8 is more than 24)"); got != c.said {
			t.Errorf("%+v: said %v\n%s", c, got, strings.Join(j.Log, "\n"))
		}
	}
}
