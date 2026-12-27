package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// The lab, 2026-12-25: a Linux with its address from DHCP was left running, and
// its new VM was not started because that address answered. The new VM's card
// has a MAC address of its own and is given another one, unless the DHCP server
// takes the copy for the source (finalize.sh, nic_leases, says which).

const mac2 = "00:50:56:aa:bb:02"

// leaseLog is the adaptation's log of a Linux: what it said of the addresses
// from DHCP, and what the look before the start found.
func leaseLog(leases, probe string) string {
	l := "[finalize] RESULT os=linux|Rocky Linux 9.4\n[finalize] RESULT virtio=yes (the guest can start from a VirtIO disk)\n"
	if leases != "" {
		l += "[finalize] RESULT dhcp-addrs=" + leases + "\n"
	}
	return l + "[finalize] RESULT addr-probe=" + probe + "\n"
}

// lookAgain asks the new VM of a held machine to look again, and takes in what
// it found.
func lookAgain(t *testing.T, m *Manager, j *Job, rcv *Node, result string) {
	t.Helper()
	if err := m.Action(j.ID, "boot", "look"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rcv.Status, _ = json.Marshal(transfer.Status{Phase: "finalized", AddrLook: &transfer.AddrLook{ID: j.SourceHold.Looking, Result: result, At: time.Now()}})
	m.addrLookStatus(rcv)
}

func TestALinuxLeaseDoesNotHoldTheCutover(t *testing.T) {
	c := newAddrCase(t)
	first := "192.0.2.10#0=" + srcMAC + "@eth0"
	both := "answered " + first + " 198.51.100.7#1=" + mac2 + "@eth1"
	for _, x := range []struct {
		name, leases, probe string
		set                 func(*Job)
		held                string // the addresses the cutover waits for
		says                string // in the record
	}{
		{"card", "192.0.2.10=card", "answered " + first, nil, "", "That is no conflict: the source has this from DHCP"},
		{"open", "192.0.2.10=id", "answered " + first, nil, "", "That does not stop the start: the source has this from DHCP"},
		{"same", "192.0.2.10=same", "answered " + first, nil, "192.0.2.10", "the new VM would be given the same address: it tells the DHCP server an identifier that was copied"},
		{"notsaid", "", "answered " + first, nil, "192.0.2.10", "two machines must not have one IP address"},
		{"another", "192.0.2.1=card", "answered " + first, nil, "192.0.2.10", ""},
		{"mackept", "192.0.2.10=card", "answered " + first, func(j *Job) { j.KeepMAC = true }, "192.0.2.10", ""},
		{"given", "192.0.2.10=card", "answered " + first, func(j *Job) { j.Target = &Target{Cards: []CardTarget{{IP: "192.0.2.10"}}} }, "192.0.2.10", ""},
		// One card fixed, one with DHCP: held for the fixed address alone.
		{"mixed", "198.51.100.7=card", both, nil, "192.0.2.10", "198.51.100.7 answers from " + mac2 + " (the source itself). That is no conflict"},
		{"twoleases", "192.0.2.10=card 198.51.100.7=id", both, nil, "", "That does not stop the start"},
	} {
		j, src, _ := c.jobLog(x.name, "linux", leaseLog(x.leases, x.probe), func(j *Job, src *Node) {
			src.Machine.NICs = append(src.Machine.NICs, inventory.NIC{Name: "ens224", MAC: mac2, Addrs: []string{"198.51.100.7/24"}})
			if x.set != nil {
				x.set(j)
			}
		})
		held := ""
		if j.SourceHold != nil {
			var ips []string
			for _, a := range j.SourceHold.Addrs {
				ips = append(ips, a.IP)
			}
			held = strings.Join(ips, " ")
		}
		if held != x.held || (held == "") != (j.State == "done") || (held == "") != (strings.Join(c.calls, ";") == "switch;start") {
			t.Errorf("%s: waits for %q, want %q (state %s, asked of the platform: %v)", x.name, held, x.held, j.State, c.calls)
		}
		if l := c.log(j); !strings.Contains(l, x.says) {
			t.Errorf("%s: the record does not say %q:\n%s", x.name, x.says, l)
		}
		if len(src.queue) != 0 {
			t.Errorf("%s: something was ordered of the source: %+v", x.name, src.queue)
		}
		if x.name == "same" {
			if b, _ := json.Marshal(j); !strings.Contains(string(b), `"lease":"same"`) {
				t.Errorf("the console is not told why: %s", b)
			}
		}
	}
}

// A Windows with a fixed address on one card and DHCP on the other waits for the fixed one
// only. Until 2026-12-27 it waited for both: the adaptation names the fixed addresses, and
// everything else counted as one that the new VM would have too.
func TestAWindowsLeaseBesideAFixedAddress(t *testing.T) {
	c := newAddrCase(t)
	fixed, leased := "192.0.2.10#0="+srcMAC+"@eth0", "198.51.100.7#1="+mac2+"@eth1"
	for _, x := range []struct {
		name, given, probe, dhcp string
		set                      func(*Job)
		held                     string // the addresses the cutover waits for
	}{
		{"both", "192.0.2.10/24 gw 192.0.2.1", fixed + " " + leased, "198.51.100.7", nil, "192.0.2.10"},
		// The fixed one was changed for the new VM: nothing is left to wait for.
		{"newaddr", "192.0.2.77/24 gw 192.0.2.1", leased, "198.51.100.7", nil, ""},
		// Nobody said where that address came from.
		{"notsaid", "192.0.2.77/24 gw 192.0.2.1", leased, "", nil, "198.51.100.7"},
		{"mackept", "192.0.2.77/24 gw 192.0.2.1", leased, "198.51.100.7", func(j *Job) { j.KeepMAC = true }, "198.51.100.7"},
		// It is a fixed one of the new VM's now.
		{"chosen", "198.51.100.7/24 gw 198.51.100.1", leased, "198.51.100.7", nil, "198.51.100.7"},
	} {
		log := "[finalize] RESULT network=scheduled (Ethernet 1: " + x.given + ")\n[finalize] RESULT addr-probe=answered " + x.probe + "\n"
		j, _, _ := c.jobLog(x.name, "windows", log, func(j *Job, src *Node) {
			src.Machine.NICs = append(src.Machine.NICs, inventory.NIC{Name: "Ethernet 2", MAC: mac2, Addrs: []string{"198.51.100.7/24"}, DHCP: x.dhcp})
			if x.set != nil {
				x.set(j)
			}
		})
		held := ""
		if j.SourceHold != nil {
			var ips []string
			for _, a := range j.SourceHold.Addrs {
				ips = append(ips, a.IP)
			}
			held = strings.Join(ips, " ")
		}
		if held != x.held || (held == "") != (j.State == "done") {
			t.Errorf("%s: waits for %q, want %q (state %s)", x.name, held, x.held, j.State)
		}
		if l := c.log(j); (x.name == "both" || x.name == "newaddr") != strings.Contains(l, "198.51.100.7 answers from "+mac2+" (the source itself). That is no conflict") {
			t.Errorf("%s: what the record says of the address from DHCP:\n%s", x.name, l)
		}
	}
}

// The source is to be shut down, and its card answers with an address from DHCP:
// no conflict, but the look has seen it on the new VM's network. When its word
// that it goes off does not come, the new VM waits for it, as for any other.
func TestALeaseStillShowsTheSourceOnThisNetwork(t *testing.T) {
	oldWait, oldPoll, oldAgent := SourceOffWait, sourceOffPoll, AgentHeadStart
	SourceOffWait, sourceOffPoll, AgentHeadStart = 60*time.Millisecond, 2*time.Millisecond, map[string]time.Duration{"linux": 20 * time.Millisecond, "windows": 20 * time.Millisecond}
	defer func() { SourceOffWait, sourceOffPoll, AgentHeadStart = oldWait, oldPoll, oldAgent }()
	c := newAddrCase(t)
	probe := "answered 192.0.2.10#0=" + srcMAC + "@eth0"
	shut := func(j *Job, _ *Node) { j.ShutdownSrc, j.SourceAfter = true, "shutdown" }
	for _, x := range []struct{ name, platform, log string }{
		{"lin", "linux", leaseLog("192.0.2.10=card", probe)},
		{"win", "windows", "[finalize] RESULT network=dhcp (nothing to restore)\n[finalize] RESULT addr-probe=" + probe + "\n"},
	} {
		// No word: it is held, and as a source that was seen on this network.
		j, _, _ := c.jobLog(x.name+"-silent", x.platform, x.log, shut)
		if h := j.SourceHold; h == nil || h.Why == "address" || !h.SameNet || strings.Contains(strings.Join(c.calls, ";"), "start") {
			t.Errorf("%s: its word is lost: state %s, hold %+v, asked of the platform: %v", x.name, j.State, h, c.calls)
		}
		// It says that it goes off: started, and the record does not say that
		// the address rests on the source's word.
		j, _, _ = c.jobLog(x.name+"-says", x.platform, x.log, func(j *Job, src *Node) { shut(j, src); saysOff(c.m, j) })
		if l := c.log(j); j.State != "done" || !strings.Contains(l, addrNoConflict) || strings.Contains(l, addrOnWord) {
			t.Errorf("%s: it goes off: %s\n%s", x.name, j.State, l)
		}
	}
	// So does a second look: another machine had the source's fixed address and
	// has let go of it, and the source still answers for the one from DHCP.
	j, _, rcv := c.jobLog("lin-again", "linux", leaseLog("198.51.100.7=card", "answered 192.0.2.10#0=00:50:56:cc:00:01@eth0 198.51.100.7#1="+mac2+"@eth1"), func(j *Job, src *Node) {
		shut(j, src)
		src.Machine.NICs = append(src.Machine.NICs, inventory.NIC{Name: "ens224", MAC: mac2, Addrs: []string{"198.51.100.7/24"}})
	})
	lookAgain(t, c.m, j, rcv, "answered 192.0.2.10#0=- 198.51.100.7#1="+mac2+"@eth1")
	var h SourceHold
	for i := 0; i < 1000 && (h.Why == "" || h.Why == "address"); i++ {
		time.Sleep(2 * time.Millisecond)
		c.m.mu.Lock()
		if j.SourceHold != nil {
			h = *j.SourceHold
		}
		c.m.mu.Unlock()
	}
	if h.Why == "" || h.Why == "address" || !h.SameNet {
		t.Errorf("looked again, and its word is lost: hold %+v\n%s", h, c.log(j))
	}
}

// A machine with a fixed address and one from DHCP waits for the fixed one. Once
// that is quiet the new VM starts, although the other still answers: a source
// that lost one of its cards goes on with the rest.
func TestTheLookAgainKnowsTheLease(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	both := "192.0.2.10#0=" + srcMAC + "@eth0 198.51.100.7#1=" + mac2 + "@eth1"
	j, _, rcv := c.jobLog("again", "linux", leaseLog("198.51.100.7=card", "answered "+both), func(_ *Job, src *Node) {
		src.Machine.NICs = append(src.Machine.NICs, inventory.NIC{Name: "ens224", MAC: mac2, Addrs: []string{"198.51.100.7/24"}})
	})
	lookAgain(t, m, j, rcv, "answered "+both)
	m.mu.Lock()
	if h := j.SourceHold; h == nil || len(h.Addrs) != 1 || h.Addrs[0].IP != "192.0.2.10" {
		t.Fatalf("still both: %+v", h)
	}
	m.mu.Unlock()
	lookAgain(t, m, j, rcv, "answered 192.0.2.10#0=- 198.51.100.7#1="+mac2+"@eth1")
	for i := 0; i < 1000; i++ {
		m.mu.Lock()
		done := j.State == "done"
		m.mu.Unlock()
		if done {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if l := c.log(j); j.State != "done" || strings.Join(c.calls, ";") != "switch;start" || !strings.Contains(l, "the new VM looked again: 198.51.100.7 answers") {
		t.Fatalf("the fixed address is free: %s %v\n%s", j.State, c.calls, l)
	}
}

// After the start: another address than the source's is right, and the same one
// beside a source that still runs is said.
func TestTheCheckKnowsTheLease(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	probe := "answered 192.0.2.10#0=" + srcMAC + "@eth0"
	reports := func(j *Job, ip string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.toolsReportIn(j, &toolsReportIn{Event: "start", Env: map[string]string{"system": "linux", "addrs": "52:54:00:00:00:01=" + ip + "/24"}}, time.Now())
	}
	for _, x := range []struct{ name, word, gets, row, state, says string }{
		{"own", "card", "192.0.2.99", rowCards, rowChecked, "the source had 192.0.2.10 from DHCP, and the new VM's card"},
		{"unknown", "", "192.0.2.99", rowCards, rowUnknown, "one given by DHCP may change"},
		{"twice", "id", "192.0.2.10", rowAddr, rowLook, "two machines have one IP address"},
		{"another", "id", "192.0.2.99", rowAddr, "", ""},
	} {
		leases := ""
		if x.word != "" {
			leases = "192.0.2.10=" + x.word
		} else {
			probe = "clear 192.0.2.10#0=-"
		}
		j, _, _ := c.jobLog("check-"+x.name, "linux", leaseLog(leases, probe), func(j *Job, _ *Node) { j.ToolsKey = &ToolsKey{} })
		probe = "answered 192.0.2.10#0=" + srcMAC + "@eth0"
		if j.State != "done" || j.Check == nil {
			t.Fatalf("%s: %s %+v", x.name, j.State, j.Check)
		}
		reports(j, x.gets)
		r := j.Check.row(x.row)
		if x.state == "" {
			if r != nil {
				t.Errorf("%s: %+v", x.name, r)
			}
			continue
		}
		if r == nil || r.State != x.state || !strings.Contains(r.Text, x.says) {
			t.Errorf("%s: %+v, want %s %q", x.name, r, x.state, x.says)
		}
	}
	// The source went off, and nobody answers at its old address: that says
	// nothing of a new VM which may have been given another one.
	j, _, _ := c.jobLog("quiet", "linux", leaseLog("192.0.2.10=id", probe), nil)
	m.mu.Lock()
	defer m.mu.Unlock()
	j.AnswerBefore = &AnswerLook{Addr: "192.0.2.10", Port: 22, How: "accepted", At: time.Now()}
	m.answerSaid(j, AnswerLook{Addr: "192.0.2.10", How: "none", At: time.Now()}, len(answerAt))
	if r := j.Check.row(rowAnswers); r == nil || r.State != rowUnknown || !strings.Contains(r.Text, "may have given the new VM another one") {
		t.Errorf("nobody at the source's old address: %+v", r)
	}
}

// The report in another language has words of its own for a look: of an answer
// that stops nothing it said that the source was taken off the network next,
// also where it was left on.
func TestTheReportSaysThatALeaseStopsNothing(t *testing.T) {
	c := newAddrCase(t)
	for _, word := range []string{"card", "id"} {
		j, _, _ := c.jobLog("report-"+word, "linux", leaseLog("192.0.2.10="+word, "answered 192.0.2.10#0="+srcMAC+"@eth0"), nil)
		var said string
		for _, l := range strings.Split(c.log(j), "\n") {
			if strings.Contains(l, "looked for 192.0.2.10") {
				said = l
			}
		}
		w := reportWords["th"]
		r := &reportMachine{Done: true, AddrLook: addrlook.Answered, AddrFound: "192.0.2.10", Trail: []reportFact{{Step: "address.look", Ph: trace.PhOK, Msg: said}}}
		found := false
		for _, g := range (reportCtx{w: w, z: time.UTC}).checks(r) {
			for _, row := range g.Rows {
				if row.Key == "addr" {
					found = row.K == rsOK && strings.Contains(row.Ev, strings.SplitN(w["p.addr.nostop"], "%s", 2)[1])
				}
			}
		}
		if said == "" || !found {
			t.Errorf("%s: the Thai report does not say it (record: %q)", word, said)
		}
		// What the adaptation wrote for the manager is no line for a reader.
		c.m.mu.Lock()
		rd := c.m.reportData(j.ID)[0]
		c.m.mu.Unlock()
		if l := strings.Join(adaptLines(rd), "\n"); !strings.Contains(l, "virtio=yes") || strings.Contains(l, "addr") || strings.Contains(l, "os=") {
			t.Errorf("%s: the adaptation's lines in the report: %q", word, l)
		}
	}
}
