package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// looksAhead lets the new VM n look, if it is asked to, and answers for it: who has which
// address ("?": it could not be looked for). It returns what was asked. m.mu held.
func looksAhead(m *Manager, n *Node, who map[string]string) string {
	n.queue = nil
	m.aheadTick(n)
	c := told(n, "addr-probe")
	if c == nil || c.Options["for"] != "network" {
		return ""
	}
	r := addrlook.Result{Verdict: addrlook.Clear}
	for _, it := range addrlook.ParseItems(c.Options["addrs"]) {
		f := addrlook.Found{Item: it}
		switch mac := who[it.IP]; mac {
		case "":
		case "?":
			f.NotLooked = "no link"
			if r.Verdict == addrlook.Clear {
				r.Verdict = addrlook.NotKnown
			}
		default:
			f.MAC, f.Iface, r.Verdict = mac, "eth0", addrlook.Answered
		}
		r.Found = append(r.Found, f)
	}
	n.Status, _ = json.Marshal(transfer.Status{AddrLook: &transfer.AddrLook{ID: c.Options["id"], Result: r.String()}})
	m.aheadTick(n)
	n.queue = nil
	return c.Options["addrs"]
}

// agesBy lets the last look of j be d older. m.mu held.
func agesBy(j *Job, d time.Duration) {
	j.aheadNext = time.Time{}
	if j.AddrAhead != nil {
		j.AddrAhead.At = j.AddrAhead.At.Add(-d)
	}
}

// The address stands on a bridge that has a MAC address of its own: the source answers with that.
// It was another machine to the manager, and every cutover waited until a person let it go on.
func TestTheSourcesBridgeIsNotAnotherMachine(t *testing.T) {
	a := newAgain(t, "linux")
	a.with(func(m *Manager) {
		a.src.VMRef, a.src.Knows = "", nil
		a.src.Machine.NICs = []inventory.NIC{{Name: "ens192", MAC: srcMAC, AboveMACs: []string{"B6:D1:7E:DE:CE:EF"}, Addrs: []string{"192.0.2.10/24"}, Gateway: "192.0.2.1"}}
		if of := looksAhead(m, a.rcv, map[string]string{"192.0.2.10": "b6:d1:7e:de:ce:ef"}); of != "192.0.2.10#0" || a.j.AddrAhead == nil || len(a.j.AddrAhead.Taken) != 0 || m.takenWait(a.j) != "" {
			t.Fatalf("%q %+v %q", of, a.j.AddrAhead, m.takenWait(a.j))
		}
		agesBy(a.j, aheadEvery)
		if looksAhead(m, a.rcv, map[string]string{"192.0.2.10": "ca:ff:89:29:cc:fd"}); m.takenWait(a.j) == "" {
			t.Fatal("another machine is not seen any more")
		}
	})
}

// The lab, 2026-12-26: a third machine had the source's address on the new VM's network.
// It was found after the source had been shut down, 13 minutes and a half of standstill for
// a cutover that did not happen. The new VM stands on that network for days before.
func TestAnAddressInUseIsSeenBeforeTheCutover(t *testing.T) {
	a := newAgain(t, "linux")
	a.with(func(m *Manager) {
		a.src.VMRef, a.src.Knows = "", nil
		a.src.Machine.NICs = []inventory.NIC{{Name: "ens192", MAC: srcMAC, Addrs: []string{"192.0.2.10/24"}, Gateway: "192.0.2.1"}}
		// The source has it, as it should: nothing is said, and it is not asked for again soon.
		if got := looksAhead(m, a.rcv, map[string]string{"192.0.2.10": srcMAC}); got != "192.0.2.10#0" {
			t.Fatalf("the new VM was asked for %q", got)
		}
		agesBy(a.j, 5*time.Hour)
		if got := looksAhead(m, a.rcv, nil); got != "" || m.addressTaken(a.j) || len(a.j.AddrAhead.Taken) != 0 {
			t.Fatalf("asked again for %q; %+v", got, a.j.AddrAhead)
		}
		// Somebody opens the Cut over dialog: it looks now.
		if m.lookAhead(a.j); looksAhead(m, a.rcv, nil) == "" {
			t.Error("the dialog did not let the new VM look")
		}
		if m.lookAhead(a.j); looksAhead(m, a.rcv, nil) != "" {
			t.Error("it looked a moment ago")
		}
		// Hours later a third machine has it.
		agesBy(a.j, 7*time.Hour)
		if got := looksAhead(m, a.rcv, map[string]string{"192.0.2.10": otherMAC}); got == "" || !m.addressTaken(a.j) {
			t.Fatalf("asked for %q; %+v", got, a.j.AddrAhead)
		}
		if v := m.addressViews(a.j); len(v) != 1 || v[0].Taken != "192.0.2.10" || v[0].TakenBy != otherMAC {
			t.Errorf("the page's view of the addresses: %+v", v)
		}
		if c := m.cutoverCheckOf(a.j); c.AddressTaken == nil || c.AddressTaken.Taken[0].MAC != otherMAC {
			t.Errorf("the dialog: %+v", c.AddressTaken)
		}
	})
	a.do("cutover", "")
	if got := a.takes(); got != "" {
		t.Errorf("the source was told %q", got)
	}
	a.with(func(m *Manager) {
		if a.j.State != "synced" || a.j.CutoverPlan == nil || !strings.Contains(a.j.PlanWait, "192.0.2.10 (MAC address "+otherMAC+")") || !strings.Contains(strings.Join(a.j.Log, "\n"), "the cutover waits: another machine on the new VM's network has") {
			t.Fatalf("%s, plan %v, it waits for %q", a.j.State, a.j.CutoverPlan, a.j.PlanWait)
		}
		// It looks at once when a cutover is ordered, and every five minutes while it waits.
		if got := looksAhead(m, a.rcv, map[string]string{"192.0.2.10": otherMAC}); got == "" {
			t.Error("the order of a cutover did not let the new VM look")
		}
		agesBy(a.j, 4*time.Minute)
		if got := looksAhead(m, a.rcv, nil); got != "" {
			t.Errorf("after four minutes it looked for %q", got)
		}
		m.cutoverPlanTick()
		if a.j.State != "synced" || a.j.CutoverPlan == nil {
			t.Fatalf("it did not wait: %s", a.j.State)
		}
		agesBy(a.j, 2*time.Minute)
		if got := looksAhead(m, a.rcv, map[string]string{"192.0.2.10": srcMAC}); got == "" || m.addressTaken(a.j) {
			t.Fatalf("asked for %q; %+v", got, a.j.AddrAhead)
		}
		a.src.LastSeen, a.rcv.LastSeen = time.Now(), time.Now()
		m.cutoverPlanTick()
		if a.j.State != "cutover" || a.j.CutoverPlan != nil {
			t.Errorf("it did not go on by itself: %s %q", a.j.State, a.j.PlanWait)
		}
		if l := strings.Join(a.j.Log, "\n"); !strings.Contains(l, "no other machine has 192.0.2.10 on the new VM's network any more") {
			t.Errorf("the record: %s", l)
		}
	})
}

// Another address is chosen for a machine whose first one is somebody else's: the cutover
// does not wait for that one any more, also where the new VM cannot look for the new one yet,
// as while a cutover waits for a person (lab, 2026-12-27: "Run cutover again" was refused).
func TestTheAddressThatWasReplacedHoldsNothing(t *testing.T) {
	a := newAgain(t, "linux")
	a.with(func(m *Manager) {
		a.src.VMRef, a.src.Knows = "", nil
		a.src.Machine.NICs = []inventory.NIC{{Name: "ens192", MAC: srcMAC, Addrs: []string{"192.0.2.10/24"}, Gateway: "192.0.2.1"}}
		a.rcv.Knows = append(a.rcv.Knows, KnowsNewAddress)
		choose := func(ip string) {
			if err := m.setAddresses(a.j, []CardChoice{{Card: 1, CardAddress: CardAddress{Address: ip + "/24", Gateway: "198.51.100.1"}}}); err != nil {
				t.Fatal(err)
			}
		}
		choose("198.51.100.20")
		if looksAhead(m, a.rcv, map[string]string{"198.51.100.20": otherMAC}); !m.addressTaken(a.j) {
			t.Fatalf("%+v", a.j.AddrAhead)
		}
		choose("198.51.100.30")
		if m.addressTaken(a.j) || m.takenWait(a.j) != "" {
			t.Errorf("it waits for %q", m.takenWait(a.j))
		}
		choose("198.51.100.20")
		if !m.addressTaken(a.j) {
			t.Error("the first one again, and nobody has it")
		}
	})
}

// A person can choose not to wait. The look at the end of the final copy knows that, for
// this machine and no other.
func TestAPersonDoesNotWaitForTheAddress(t *testing.T) {
	for _, x := range []struct {
		name, at string
		goes     bool
	}{{"the same machine", otherMAC, true}, {"another one", "00:50:56:cc:dd:77", false}} {
		t.Run(x.name, func(t *testing.T) {
			a := newAgain(t, "linux")
			a.with(func(m *Manager) {
				a.src.VMRef, a.src.Knows = "", nil
				a.src.Machine.NICs = []inventory.NIC{{Name: "ens192", MAC: srcMAC, Addrs: []string{"192.0.2.10/24"}, Gateway: "192.0.2.1"}}
				looksAhead(m, a.rcv, map[string]string{"192.0.2.10": srcMAC})
			})
			if err := a.m.Action("db", "accept-address", "yes"); err == nil || !strings.Contains(err.Error(), "there is nothing to accept") {
				t.Errorf("with no other machine: %v", err)
			}
			a.with(func(m *Manager) {
				agesBy(a.j, 7*time.Hour)
				looksAhead(m, a.rcv, map[string]string{"192.0.2.10": otherMAC})
			})
			a.do("accept-address", "yes")
			a.do("accept-address", "no")
			a.with(func(m *Manager) {
				if !m.addressTaken(a.j) {
					t.Error("taken back, and it does not wait")
				}
			})
			a.do("accept-address", "yes")
			a.m.noteCutoverBy("db", "accept-address", "yes", "an operator")
			a.with(func(m *Manager) {
				// The next look finds the same machine: the person's word stands.
				agesBy(a.j, 6*time.Minute)
				looksAhead(m, a.rcv, map[string]string{"192.0.2.10": otherMAC})
				if m.addressTaken(a.j) || a.j.AddrAhead.AcceptedBy != "an operator" || len(m.takenAhead(a.j)) != 1 {
					t.Errorf("%+v", a.j.AddrAhead)
				}
			})
			a.do("cutover", "")
			a.with(func(m *Manager) {
				if a.j.State != "cutover" {
					t.Fatalf("it did not start: %s %q", a.j.State, a.j.PlanWait)
				}
			})
			a.takes()
			r := goodFinal()
			r.FinalizeLog += "\n[finalize] RESULT addr-probe=answered 192.0.2.10#0=" + x.at + "@eth0\n"
			a.says(Report{Done: true, Result: r, SourceDone: "shutdown", SourcePower: "off", SourcePowerAt: time.Now()})
			a.with(func(m *Manager) {
				held, l := a.j.SourceHold != nil && a.j.SourceHold.Why == "address", strings.Join(a.j.Log, "\n")
				if held == x.goes || strings.Contains(l, "not the source). A person chose to cut over all the same") != x.goes {
					t.Errorf("held %v (%+v), state %s\n%s", held, a.j.SourceHold, a.j.State, l)
				}
			})
		})
	}
}

// What is not asked for, because who has it now says nothing of later, and what is.
func TestWhichAddressesAreLookedForAhead(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	look := func(set func(j *Job, src, rcv *Node)) (string, *Job) {
		n++
		j, _, rcv := moving(m, "m"+string(rune('a'+n)), set)
		return looksAhead(m, rcv, nil), j
	}
	const its = "192.0.2.10#0"
	for _, x := range []struct {
		name, want string
		set        func(j *Job, src, rcv *Node)
	}{
		{"a fixed address", its, nil},
		{"before the first copy", its, func(j *Job, _, _ *Node) { j.State = "ready" }},
		{"after a copy that failed", its, func(j *Job, _, _ *Node) { j.State = "failed" }},
		{"while a copy runs", "", func(j *Job, _, _ *Node) { j.State = "syncing" }},
		{"from DHCP", "", func(_ *Job, src, _ *Node) { src.Machine.NICs[0].DHCP = "192.0.2.10" }},
		{"one of the two is from DHCP", "192.0.2.11#0", func(_ *Job, src, _ *Node) {
			src.Machine.NICs[0].Addrs, src.Machine.NICs[0].DHCP = []string{"192.0.2.10/24", "192.0.2.11/24"}, "192.0.2.10"
		}},
		{"nobody says where it is from", "", func(_ *Job, src, _ *Node) { src.Machine.NICs[0].Gateway = "" }},
		{"two servers share it", "", func(j *Job, _, _ *Node) {
			j.StandIns = []inventory.StandIn{{Kind: inventory.StandAddress, Addrs: []string{"192.0.2.10"}}}
		}},
		{"another one was chosen", "198.51.100.20#0", func(j *Job, _, _ *Node) {
			j.NewAddrs = []CardAddress{{Address: "198.51.100.20/25", Gateway: "198.51.100.1"}}
		}},
		{"the source started from the hcimig image", "", func(_ *Job, src, _ *Node) { src.Machine.BootImage = true }},
		{"the look is off for it", "", func(j *Job, _, _ *Node) { j.Params["address_check"] = "off" }},
		{"it only says it", "", func(j *Job, _, _ *Node) { j.Params["address_check"] = "warn" }},
		{"the new VM is started by hand", "", func(j *Job, _, _ *Node) { j.StartDest = false }},
		{"a test runs in the new VM", "", func(j *Job, _, _ *Node) { j.Test = &TestRun{State: "running"} }},
	} {
		if got, _ := look(x.set); got != x.want {
			t.Errorf("%s: asked for %q, not %q", x.name, got, x.want)
		}
	}
	// A boot image from before this never answers: nothing is known, and it is not asked at every turn.
	j, _, rcv := moving(m, "old", nil)
	m.aheadTick(rcv)
	if told(rcv, "addr-probe") == nil {
		t.Fatal("it was not asked")
	}
	j.aheadLook.at, rcv.queue = time.Now().Add(-3*AddrLookWait), nil
	for i := 0; i < 3; i++ {
		m.aheadTick(rcv)
	}
	if told(rcv, "addr-probe") != nil || j.AddrAhead != nil || j.aheadLook != nil || m.addressTaken(j) {
		t.Errorf("an older boot image: %+v, orders %+v", j.AddrAhead, rcv.queue)
	}
	// A chosen address that somebody has: the wait, and the note where it was chosen. The
	// card loses its link: what was known stays. Another address is looked for at once.
	j, _, rcv = moving(m, "chosen", func(j *Job, _, _ *Node) { j.NewAddrs = []CardAddress{{Address: "198.51.100.20/25"}} })
	looksAhead(m, rcv, map[string]string{"198.51.100.20": otherMAC})
	if !m.addressTaken(j) || j.NewAddrs[0].TakenBy != otherMAC || m.addressViews(j)[0].Taken != "" {
		t.Errorf("a chosen address: %+v %+v", j.AddrAhead, j.NewAddrs)
	}
	agesBy(j, 6*time.Minute)
	if looksAhead(m, rcv, map[string]string{"198.51.100.20": "?"}) == "" || !m.addressTaken(j) || j.NewAddrs[0].TakenBy != otherMAC {
		t.Errorf("without a link: %+v %+v", j.AddrAhead, j.NewAddrs)
	}
	j.NewAddrs, j.aheadNext = []CardAddress{{Address: "198.51.100.21/25"}}, time.Time{}
	if got := looksAhead(m, rcv, nil); got != "198.51.100.21#0" || m.addressTaken(j) {
		t.Errorf("another address: asked for %q, %+v", got, j.AddrAhead)
	}
	// An answer that comes when the cutover has begun: the look at its end is the one that counts.
	j.aheadSoon = true
	m.aheadTick(rcv)
	j.State = "cutover"
	rcv.Status, _ = json.Marshal(transfer.Status{AddrLook: &transfer.AddrLook{ID: told(rcv, "addr-probe").Options["id"], Result: "answered 198.51.100.21#0=" + otherMAC + "@eth0"}})
	if m.aheadTick(rcv); j.aheadLook != nil || len(j.AddrAhead.Taken) != 0 {
		t.Errorf("after the start: %+v", j.AddrAhead)
	}
	j.State = "synced"
	// A cutover planned in ten minutes: one look more. In an hour: not yet.
	for _, x := range []struct {
		in   time.Duration
		more bool
	}{{10 * time.Minute, true}, {time.Hour, false}} {
		at := time.Now().Add(x.in)
		j.CutoverPlan = &at
		agesBy(j, 20*time.Minute)
		if got := looksAhead(m, rcv, nil); (got != "") != x.more {
			t.Errorf("a cutover in %v: asked for %q", x.in, got)
		}
		j.AddrAhead.At = time.Now()
	}
}
