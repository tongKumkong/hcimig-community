package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// wasOffJob is addrCase.job for a source with "shut down" chosen that was
// off already when its final copy was to shut it down: its reader says so
// during the final copy (Report.SourceWasOff), then the copy ends.
func wasOffJob(c lookCase, id, platform, result string, dc bool) (*Job, *Node) {
	m := c.m
	m.mu.Lock()
	c.calls = nil
	src := &Node{ID: "src-" + id, Name: id, Kind: "agent", Secret: "s-" + id, LastSeen: time.Now(), wake: make(chan struct{}, 1), VMRef: "vm-" + id, Knows: []string{KnowsSourceLook},
		Machine: &inventory.Machine{Platform: platform, NICs: []inventory.NIC{{Name: "ens192", MAC: strings.ToUpper(srcMAC), Addrs: []string{"192.0.2.10/24"}}}}}
	if dc {
		src.Machine.Roles = []inventory.Role{{Kind: inventory.RoleDC, Evidence: "NTDS"}}
	}
	rcv := &Node{ID: "rcv-" + id, Name: "vm-" + id, Kind: "receiver", JobID: id, LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes[src.ID], m.Nodes[rcv.ID] = src, rcv
	j := &Job{ID: id, Name: id, Destination: "a", State: "cutover", StartDest: true, KeepAgent: true, ShutdownSrc: true, SourceNode: src.ID, Receiver: rcv.ID, PassNo: 1,
		VM: &dest.VM{ID: "1", Name: id}, Spec: &dest.VMSpec{Name: id}, Passes: []Pass{{Final: true, Start: time.Now().Add(-30 * time.Second)}}}
	j.final = true
	m.Jobs[id] = j
	m.mu.Unlock()
	if err := m.report(src.ID, src.Secret, &Report{Job: id, Pass: 1, SourceWasOff: true}); err != nil {
		c.t.Fatal(err)
	}
	m.mu.Lock()
	m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: addrLog(result)}, "")
	m.mu.Unlock()
	return j, src
}

// R2, the lab, release 144 (lane vmware): "shut the source down before the
// final copy" with a source that was off already. hcimig did not shut it
// down, so it never starts it; but it was not watched while the cutover
// was held either: started by hand meanwhile, no warning came and boot
// started the new VM beside it. Now it is looked at as a source hcimig
// shut down, without becoming one.
func TestSourceOffAlreadyIsWatchedNotStarted(t *testing.T) {
	c := lookCase{newAddrCase(t), t}
	m := c.m
	since := time.Now().Add(-90 * time.Second).UTC()
	on := true
	answer := func() *SourceLook {
		if on {
			return &SourceLook{On: true, State: "poweredOn", Since: &since}
		}
		return &SourceLook{On: false, State: "poweredOff"}
	}

	// Held, started by hand: the watch sees it, nothing is started beside
	// it, and giving up starts nothing.
	j, src := wasOffJob(c, "held", "vmware", heldAnswer, false)
	stop := fakeLookReader(m, src, answer)
	defer stop()
	m.mu.Lock()
	if !m.srcWatched(j) || j.SrcOffFirst || !strings.Contains(j.Detail, "was off before the final copy already") {
		m.mu.Unlock()
		t.Fatalf("held: watched %v off-first %v detail %q", m.srcWatched(j), j.SrcOffFirst, j.Detail)
	}
	m.srcWatchTick()
	m.mu.Unlock()
	c.waitFor("the warning", func() bool { return j.SrcStarted != nil })
	if l := c.log(j); !strings.Contains(l, "the source was started, not by hcimig") || len(c.calls) != 0 {
		t.Fatalf("watch:\n%s", l)
	}
	if err := m.Action("held", "boot", ""); err == nil || len(c.calls) != 0 {
		t.Fatalf("the new VM beside the running source: %v %v", err, c.calls)
	}
	if err := m.Action("held", "stop", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.srcBackOnTick()
	if told(src, "start-source") != nil || told(src, "shutdown-source") != nil {
		m.mu.Unlock()
		t.Fatalf("given up: %+v", src.queue)
	}
	m.mu.Unlock()

	// A domain controller started by hand while held: refused, also on a
	// person's word once it is off again.
	j, src = wasOffJob(c, "dc", "vmware", heldAnswer, true)
	stopDC := fakeLookReader(m, src, answer)
	defer stopDC()
	if err := m.Action("dc", "boot", ""); err == nil || !strings.Contains(err.Error(), "domain controller") || len(c.calls) != 0 {
		t.Fatalf("a domain controller that ran: %v %v", err, c.calls)
	}

	// Straight: not told to shut down at the end (R2a), the record says it
	// was off already; going back does not start it (R2c).
	j, src = wasOffJob(c, "straight", "vmware", "", false)
	m.mu.Lock()
	defer m.mu.Unlock()
	l := strings.Join(j.Log, "\n")
	if j.State != "done" || told(src, "shutdown-source") != nil || !strings.Contains(l, "it was off already before the final copy (hcimig did not shut it down and does not start it)") || j.SrcOffFirst {
		t.Fatalf("straight: %q queue %+v\n%s", j.State, src.queue, l)
	}
	said, byHand := m.goBackSource(j, cutAfter(j), "going back")
	if told(src, "start-source") != nil || byHand || strings.Contains(strings.Join(j.Log, "\n"), "which was shut down for the cutover") || !strings.Contains(said, "was off before the cutover and was left off") {
		t.Fatalf("go-back: %q %v queue %+v", said, byHand, src.queue)
	}
}
