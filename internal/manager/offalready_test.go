package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// keptJob is addrCase.job for a source that is to be left as it is and that was switched
// off when its final copy was ordered: its reader says how it found it (power), then the
// copy ends.
func keptJob(c lookCase, id, power, result string, dc bool) (*Job, *Node) {
	m := c.m
	m.mu.Lock()
	src := &Node{ID: "src-" + id, Name: id, Kind: "agent", JobID: id, Secret: "s-" + id, LastSeen: time.Now(), wake: make(chan struct{}, 1), Conn: "vc", VMRef: "vm-" + id, Knows: []string{KnowsSourceLook},
		Power: "off", PowerAt: time.Now().Add(-time.Hour),
		Machine: &inventory.Machine{Platform: "vmware", NICs: []inventory.NIC{{Name: "ens192", MAC: strings.ToUpper(srcMAC), Addrs: []string{"192.0.2.10/24"}}}}}
	rcv := &Node{ID: "rcv-" + id, Name: "vm-" + id, Kind: "receiver", JobID: id, LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes[src.ID], m.Nodes[rcv.ID] = src, rcv
	j := &Job{ID: id, Name: id, Destination: "a", State: "cutover", StartDest: true, KeepAgent: true, SourceNode: src.ID, Receiver: rcv.ID, PassNo: 1, IntervalMin: 60,
		VM: &dest.VM{ID: "1", Name: id}, Spec: &dest.VMSpec{Name: id}}
	if dc {
		j.GuestRoles = &GuestRoles{Roles: []inventory.Role{{Kind: inventory.RoleDC, Evidence: "NTDS"}}}
	}
	m.Jobs[id] = j
	if why := m.dcHold(j); why != "" {
		c.t.Errorf("%s: the cutover of a machine that is off is held: %s", id, why)
	}
	j.Passes = []Pass{{Final: true, Start: time.Now().Add(-30 * time.Second), SourceOff: m.offAlready(j)}}
	j.final = true
	m.mu.Unlock()
	if !j.Passes[0].SourceOff {
		c.t.Fatalf("%s: the source is off when the final copy is ordered", id)
	}
	if err := m.report(src.ID, src.Secret, &Report{Job: id, Pass: 1, SourcePower: power, SourcePowerAt: time.Now()}); err != nil {
		c.t.Fatal(err)
	}
	m.mu.Lock()
	m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: addrLog(result)}, "")
	m.mu.Unlock()
	return j, src
}

// A domain controller that is switched off gives the others nothing that its final copy
// would miss: its cutover was held all the same, because its source "keeps running". One
// that somebody starts before that copy reads it is held then, before anything is switched.
func TestADomainControllerThatIsOffAlready(t *testing.T) {
	c := lookCase{newAddrCase(t), t}
	m := c.m

	j, src := keptJob(c, "dc-off", "off", "", true)
	m.mu.Lock()
	if j.State != "done" || len(src.queue) != 0 || logCount(j, "it was off before the cutover and stays off, as it is") != 1 {
		t.Errorf("off: %q %q, told %+v\n%s", j.State, j.Detail, src.queue, strings.Join(j.Log, "\n"))
	}
	m.mu.Unlock()

	was := len(c.calls)
	j, src = keptJob(c, "dc-on", "on", "", true)
	m.mu.Lock()
	const said = "the cutover was stopped before anything was switched: the source was off when it began, and was started before the final copy read it. This machine is a domain controller, and as set up its source keeps running on the network"
	if j.State != "failed" || j.FailedStep != "guest.roles" || !strings.HasPrefix(j.Detail, said) || !strings.Contains(j.Detail, "Choose that the source is shut down") {
		t.Errorf("started before its final copy: %q at %q: %s", j.State, j.FailedStep, j.Detail)
	}
	if len(c.calls) != was || len(src.queue) != 0 || cutoverHeld(j) || j.IntervalMin != 60 || !j.NextSync.After(time.Now()) {
		t.Errorf("something was done all the same: %v, told %+v, next copy %v", c.calls[was:], src.queue, j.NextSync)
	}
	if err := m.startCutover(j); err == nil || !strings.Contains(err.Error(), "domain controller") {
		t.Errorf("tried again while it runs: %v", err)
	}
	m.mu.Unlock()

	// Of a machine that ran all the time nobody says that it was started.
	m.mu.Lock()
	if why := m.startedSince(j, &Pass{}, false); why != "" {
		t.Error(why)
	}
	m.mu.Unlock()

	// Nothing of the kind for another machine: it is left running, as chosen.
	j, _ = keptJob(c, "web-on", "on", "", false)
	if j.State != "done" || j.CutSrc != "" || j.Passes[0].SourceOff {
		t.Errorf("a web server: %q %q, off %v (%q)", j.State, j.Detail, j.Passes[0].SourceOff, j.CutSrc)
	}
}

// What a machine is used for is said for the state it is in: nothing writes to the
// databases of one that is off, whatever is chosen for its source.
func TestTheRolesOfAMachineThatIsOff(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	src := r.source("src", "", true, "Windows Server 2012 R2")
	src.Machine.Platform = "vmware"
	j := &Job{ID: "j", Name: "j", SourceNode: "src", Destination: "d", State: "synced", GuestRoles: &GuestRoles{Roles: []inventory.Role{
		{Kind: inventory.RoleDC, Evidence: "NTDS"},
		{Kind: inventory.RoleMySQL, Name: "MySQL57", Stop: []string{"MySQL57"}, OldTables: 3},
		{Kind: inventory.RoleRedis, Stop: []string{"redis"}},
		{Kind: inventory.RoleDHCP, Partners: "the other DHCP server", Stop: []string{"DHCPServer"}},
	}}}
	src.JobID, m.Jobs["j"] = "j", j
	notes := func() string {
		l, _ := m.cutoverRoles(j)
		var out []string
		for _, c := range l {
			out = append(out, c.Kind+": "+c.Note)
		}
		return strings.Join(out, "\n")
	}
	for _, after := range []string{"keep", "disconnect", "shutdown"} {
		j.SourceAfter, j.ShutdownSrc = after, after == "shutdown"
		src.Power, src.PowerAt = "off", time.Now()
		s := notes()
		if n := strings.Count(s, "the source is switched off"); n != 4 || strings.Contains(s, "last day") || m.dcHold(j) != "" || !m.rolesBlindMattersNot(j) {
			t.Errorf("off, %s: said %d times, held %q\n%s", after, n, m.dcHold(j), s)
		}
	}
	j.SourceAfter, j.ShutdownSrc = "keep", false
	src.Power, src.PowerAt = "on", time.Now()
	if s := notes(); strings.Contains(s, "switched off") || m.dcHold(j) == "" || m.rolesBlindMattersNot(j) {
		t.Errorf("one that runs: held %q\n%s", m.dcHold(j), s)
	}
	// hcimig shuts it down for this cutover: that is said, not that it was off.
	j.SourceAfter, j.ShutdownSrc, j.State, j.SrcOffFirst = "shutdown", true, "cutover", true
	src.Power, src.PowerAt = "off", time.Now()
	if s := notes(); strings.Contains(s, "switched off") || !strings.Contains(s, "the source is shut down before the final copy") {
		t.Errorf("shut down for the cutover:\n%s", s)
	}
	// Cut over: what counts is how the final copy found it.
	j.State, j.SrcOffFirst, j.SourceAfter, j.ShutdownSrc = "done", false, "keep", false
	j.Passes = []Pass{{Final: true, SourceOff: true}, {}}
	if !m.closedForCopy(j, src, j.GuestRoles.Roles[1], nil) {
		t.Error("off for its final copy: its tables were closed")
	}
	j.Passes[0].SourceOff = false
	if m.closedForCopy(j, src, j.GuestRoles.Roles[1], nil) {
		t.Error("switched off after its final copy: its tables were open")
	}
}

func (m *Manager) rolesBlindMattersNot(j *Job) bool { return !m.rolesBlindMatters(j) }

// A source that was off and is left as it is does not run on beside the new VM: its page,
// its report and going back say so, and when it is started later somebody is told.
func TestASourceThatWasOffStaysOff(t *testing.T) {
	c := lookCase{newAddrCase(t), t}
	m := c.m
	for id, after := range map[string]string{"kept": "keep", "netoff": "disconnect", "netfail": "disconnect"} {
		j, src := keptJob(c, id, "off", heldAnswer, false)
		m.mu.Lock()
		if j.State != "failed" || !cutoverHeld(j) {
			t.Fatalf("held: %q %s", j.State, j.Detail)
		}
		j.SourceAfter = after
		moment := time.Now()
		j.FinalMoment = &moment
		m.mu.Unlock()
		if after == "disconnect" {
			// Its reader takes the cards of a VM that is off away as well. Where its
			// platform refuses that, the two cannot meet all the same.
			ph := map[string]string{"netoff": trace.PhOK, "netfail": trace.PhFail}[id]
			go func(id string, j *Job, src *Node) {
				for ordered := false; !ordered; time.Sleep(time.Millisecond) {
					withLock(m, func() {
						if ordered = told(src, "disconnect-source") != nil && j.srcOffWaiting; ordered {
							m.sourceOffEvent(j, &trace.Event{Step: "power.source-off", Role: "source", Pass: 1, Ph: ph})
						}
					})
				}
			}(id, j, src)
		}
		began := time.Now()
		if err := m.Action(id, "boot", ""); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if after == "disconnect" {
			want, line := "net-off", "the source is off the network (its platform said so"
			if id == "netfail" {
				want, line = "was-off", "the source's network cards were not disconnected (see the line above). It is switched off, so the new VM was started all the same"
			}
			if s := strings.Join(j.Log, "\n"); j.State != "done" || j.CutSrc != want || !strings.Contains(s, line) || j.SrcUnsure != nil || m.oldOn(j) || time.Since(began) > 20*time.Second {
				t.Errorf("%s: %q, %q, %+v, runs %v, after %s\n%s", id, j.State, j.CutSrc, j.SrcUnsure, m.oldOn(j), time.Since(began), s)
			}
			m.mu.Unlock()
			continue
		}
		if j.State != "done" || j.CutSrc != "was-off" || m.oldOn(j) || m.oldState(j) != "off" || len(src.queue) != 0 || j.RanOn != nil {
			t.Errorf("%s: %q, source %q, runs %v, now %q, ran on %+v, told %+v", id, j.State, j.CutSrc, m.oldOn(j), m.oldState(j), j.RanOn, src.queue)
		}
		// Started weeks later.
		began = time.Now().Add(3 * time.Hour)
		m.oldSays(j, "on", began, began.Add(time.Second), oldSettles)
		if m.oldState(j) != "on" || oldFoundOf(j) != foundOnAgain {
			t.Errorf("%s: on again: now %q, found %q", id, m.oldState(j), oldFoundOf(j))
		}
		j.SrcUnsure = nil
		said, byHand := m.goBackSource(j, cutAfter(j), "going back")
		if len(src.queue) != 0 || byHand || !strings.HasPrefix(said, leftOffSaid) {
			t.Errorf("%s: going back: %q (by hand %v), told %+v", id, said, byHand, src.queue)
		}
		m.mu.Unlock()
	}
}

func oldFoundOf(j *Job) string {
	if j.SrcUnsure == nil {
		return ""
	}
	return j.SrcUnsure.Found
}

// A cutover that waits before its last step is given up: nothing was done to the source,
// and it is not started.
func TestGivingUpACutoverWhoseSourceWasOff(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	src := r.source("src", "", true, "")
	src.Power, src.PowerAt = "off", time.Now()
	j := &Job{ID: "j", Name: "j", SourceNode: "src", Destination: "d", State: "failed", StartRefused: "no memory left", Passes: []Pass{{Final: true, SourceOff: true}}}
	src.JobID, m.Jobs["j"] = "j", j
	if m.sourceOff(j, src); j.CutSrc != "was-off" {
		t.Fatalf("%q", j.CutSrc)
	}
	if s := m.heldSrcState(j); !strings.Contains(s, "hcimig leaves it off, also if this cutover is given up") {
		t.Error(s)
	}
	if s := m.heldSourceBack(j, m.srcNotTaken(j)); s != "Nothing was done to the source: it was off before the cutover and stays off" || j.CutSrc != "" {
		t.Errorf("%q %q", s, j.CutSrc)
	}
	if len(src.queue) != 0 || j.SrcOffFirst || j.SrcBackAsk != nil {
		t.Errorf("told %+v, %+v", src.queue, j.SrcBackAsk)
	}
}

// The report of it, in both languages.
func TestReportOfASourceThatWasOff(t *testing.T) {
	r := newOldVMRig(t)
	m := r.m
	for id, after := range map[string]string{"kept": "keep", "netoff": "disconnect", "shut": "shutdown"} {
		j, _ := r.done(id, "was-off", 2*time.Hour)
		m.mu.Lock()
		j.SourceAfter, j.CutAfter, j.ShutdownSrc = after, after, after == "shutdown"
		j.Passes[len(j.Passes)-1].SourceOff = true
		if after == "disconnect" {
			j.CutSrc, j.OffBeforeFinal = "net-off", "net-off"
		}
		m.mu.Unlock()
		r.reads(id, "en", "It was off already before the final copy (hcimig did not shut it down)", "off already before the cutover, not deleted", "!left running", "!keeps running", "!Its system kept running", "!The source stayed on")
		r.reads(id, "th", "ต้นทางปิดอยู่แล้วก่อนรอบสุดท้าย", "ปิดอยู่ก่อน Cutover แล้ว ยังไม่ถูกลบ", "!ต้นทางยังทำงานต่อ", "!ทำงานต่อบนเครือข่าย", "!เครื่องยังทำงานต่อ")
	}
	// One that runs is said to run.
	j, _ := r.done("runs", "", 2*time.Hour)
	m.mu.Lock()
	j.SourceAfter, j.CutAfter = "keep", "keep"
	m.mu.Unlock()
	r.reads("runs", "en", "The source was left running, as chosen", "!It was off already")
}
