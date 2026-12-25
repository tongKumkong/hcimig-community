package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// fakeLookReader answers the manager's CmdSourceLook for src with what
// answer returns at that moment (nil: no answer, as an older or silent
// reader). It returns its stop. Called without the lock.
func fakeLookReader(m *Manager, src *Node, answer func() *SourceLook) (stop func()) {
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(2 * time.Millisecond):
			}
			m.mu.Lock()
			for i := 0; i < len(src.queue); i++ {
				cmd := src.queue[i]
				if cmd.Cmd != CmdSourceLook {
					continue
				}
				src.queue = append(src.queue[:i:i], src.queue[i+1:]...)
				i--
				if a := answer(); a != nil {
					a.ID = cmd.Options["id"]
					if j := m.Jobs[cmd.Job]; j != nil {
						m.sourceLookSaid(j, a)
					}
				}
			}
			m.mu.Unlock()
		}
	}()
	return func() { close(done) }
}

type lookCase struct {
	*addrCase
	t *testing.T
}

func (c lookCase) waitFor(what string, ok func() bool) {
	c.t.Helper()
	for i := 0; i < 1000; i++ {
		c.m.mu.Lock()
		done := ok()
		c.m.mu.Unlock()
		if done {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	c.t.Fatalf("did not happen: %s", what)
}

// clear has the new VM's boot image look again and find nobody: the
// cutover that waited goes on by itself (address-clear), as on the lab.
func (c lookCase) clear(j *Job, rcv *Node) {
	c.t.Helper()
	if err := c.m.Action(j.ID, "boot", "look"); err != nil {
		c.t.Fatal(err)
	}
	c.m.mu.Lock()
	id := j.SourceHold.Looking
	rcv.Status, _ = json.Marshal(transfer.Status{Phase: "finalized", AddrLook: &transfer.AddrLook{ID: id, Result: "clear 192.0.2.10#0=-", At: time.Now()}})
	c.m.addrLookStatus(rcv)
	c.m.mu.Unlock()
}

const heldAnswer = "answered 192.0.2.10#0=" + otherMAC + "@eth0"

func offFirstJob(dc bool) func(j *Job, src *Node) {
	return func(j *Job, src *Node) {
		j.ShutdownSrc, j.SrcOffFirst, j.SrcOffFinal = true, true, "off"
		at := time.Now().Add(-6 * time.Minute).UTC()
		j.SrcOffSaid = &at
		src.Knows = []string{KnowsSourceLook}
		if dc {
			src.Machine.Roles = []inventory.Role{{Kind: inventory.RoleDC, Evidence: "NTDS"}}
		}
	}
}

// G7, release 143 (lab 2026-12-11): a held cutover whose source was shut
// down before the final copy, the source started by hand on its host while
// it waited, released by "start-held look". The old code went on, wrote
// "the source is off" and started the new VM beside the running source.
func TestHeldCutoverSourceStartedOutside(t *testing.T) {
	old := srcLookWait
	srcLookWait = 2 * time.Second
	defer func() { srcLookWait = old }()
	c := lookCase{newAddrCase(t), t}
	m := c.m
	on := true
	since := time.Now().Add(-3 * time.Minute).UTC()
	silent := false
	answer := func() *SourceLook {
		if silent {
			return nil
		}
		if on {
			return &SourceLook{On: true, State: "Running", Since: &since, Cards: true}
		}
		return &SourceLook{On: false, State: "Off", Cards: true}
	}

	// A domain controller: refused, with the fact; nothing switched.
	j, src, rcv := c.job("ran-dc", "hyperv", heldAnswer, offFirstJob(true))
	stop := fakeLookReader(m, src, answer)
	c.clear(j, rcv)
	c.waitFor("the record of the source started outside", func() bool {
		return j.SrcStarted != nil && strings.Contains(strings.Join(j.Log, "\n"), "domain controller, was started again, not by hcimig")
	})
	l := c.log(j)
	if j.State != "failed" || len(c.calls) != 0 || strings.Contains(l, "the source is off:") || !strings.Contains(l, "the source was started, not by hcimig") || told(src, "sync") != nil {
		t.Fatalf("a domain controller started outside while held: state %q calls %v\n%s", j.State, c.calls, l)
	}
	if err := m.Action("ran-dc", "boot", ""); err == nil || !strings.Contains(err.Error(), "domain controller") || len(c.calls) != 0 {
		t.Fatalf("anyway on a domain controller that ran: %v %v", err, c.calls)
	}
	stop()

	// Another machine: held for a person (hcimig does not shut down what
	// somebody started), no new final copy by itself.
	j, src, rcv = c.job("ran", "vmware", heldAnswer, offFirstJob(false))
	stop = fakeLookReader(m, src, answer)
	defer stop()
	c.clear(j, rcv)
	c.waitFor("the record of the source started outside", func() bool { return j.SrcStarted != nil })
	l = c.log(j)
	if j.State != "failed" || j.SourceHold == nil || len(c.calls) != 0 || told(src, "sync") != nil || told(src, "shutdown-source") != nil ||
		!strings.Contains(l, "hcimig does not shut it down again: ") || !strings.Contains(j.Detail, "the source was started, not by hcimig") || j.SrcOffFirst {
		t.Fatalf("another machine started outside while held: state %q calls %v queue %+v detail %q\n%s", j.State, c.calls, src.queue, j.Detail, l)
	}
	// Anyway while it runs: refused, never beside it.
	if err := m.Action("ran", "boot", ""); err == nil || !strings.Contains(err.Error(), "not off now") || len(c.calls) != 0 {
		t.Fatalf("anyway while the source runs: %v %v", err, c.calls)
	}
	// Its reader does not answer (the lab, release 144: the reader of a
	// source powered off by hand ended at every look): refused, and the
	// record does not also say that a person let the cutover go on.
	m.mu.Lock()
	silent = true
	m.mu.Unlock()
	if err := m.Action("ran", "boot", ""); err == nil || !strings.Contains(err.Error(), "cannot see that it is off now") || len(c.calls) != 0 {
		t.Fatalf("anyway with a silent reader after the source ran: %v %v", err, c.calls)
	}
	if l := c.log(j); strings.Contains(l, "a person let the cutover go on") || !strings.Contains(l, "the new VM is not started") {
		t.Fatalf("a refused start is also written as let go on:\n%s", l)
	}
	// Shut down by the person: anyway starts it, and the record says what
	// the new VM misses.
	m.mu.Lock()
	on, silent = false, false
	m.mu.Unlock()
	if err := m.Action("ran", "boot", ""); err != nil {
		t.Fatal(err)
	}
	l = c.log(j)
	if j.State != "done" || strings.Join(c.calls, ";") != "switch;start" || told(src, "shutdown-source") != nil || !strings.Contains(l, "a person started the new VM from the final copy although the source was started again, not by hcimig") ||
		!strings.Contains(l, "it ran after the final copy, not started by hcimig") || j.OffBeforeFinal != "" || j.SrcStarted == nil || j.SrcStarted.Since == nil {
		t.Fatalf("anyway after the source is off again: %q %v\n%s", j.State, c.calls, l)
	}
}

// A reader that does not answer, or is older than the question: not
// confirmed. The manager's own release does not go on; a person's word
// does, recorded as theirs.
func TestHeldCutoverSourceNotConfirmed(t *testing.T) {
	old := srcLookWait
	srcLookWait = 60 * time.Millisecond
	defer func() { srcLookWait = old }()
	c := lookCase{newAddrCase(t), t}
	m := c.m

	j, src, rcv := c.job("silent", "vmware", heldAnswer, offFirstJob(false))
	c.clear(j, rcv)
	c.waitFor("the wait that could not be confirmed", func() bool {
		return strings.Contains(strings.Join(j.Log, "\n"), "could not confirm that the source is still off") && j.busy == ""
	})
	if j.State != "failed" || j.SourceHold == nil || len(c.calls) != 0 || !strings.Contains(c.log(j), "did not answer within") {
		t.Fatalf("a silent reader: %q %v\n%s", j.State, c.calls, c.log(j))
	}
	if err := m.Action("silent", "boot", ""); err != nil {
		t.Fatal(err)
	}
	if l := c.log(j); j.State != "done" || !strings.Contains(l, "a person let the cutover go on although hcimig could not confirm") || !strings.Contains(l, "that it is still off could not be confirmed") {
		t.Fatalf("anyway with a silent reader: %q\n%s", j.State, l)
	}
	_ = src

	// An older reader: not asked, said at once.
	j, src, rcv = c.job("older", "vmware", heldAnswer, offFirstJob(false))
	m.mu.Lock()
	src.Knows = nil
	m.mu.Unlock()
	c.clear(j, rcv)
	c.waitFor("the wait with an older reader", func() bool {
		return strings.Contains(strings.Join(j.Log, "\n"), "older than this question")
	})
	if j.State != "failed" || len(c.calls) != 0 || told(src, CmdSourceLook) != nil {
		t.Fatalf("an older reader: %q %v", j.State, c.calls)
	}
}

// While the cutover waits, the watch asks; a source started meanwhile is
// in the record at once, before anybody releases.
func TestWatchSeesSourceStartedWhileHeld(t *testing.T) {
	c := lookCase{newAddrCase(t), t}
	m := c.m
	since := time.Now().Add(-90 * time.Second).UTC()
	j, src, _ := c.job("watch", "hyperv", heldAnswer, offFirstJob(false))
	stop := fakeLookReader(m, src, func() *SourceLook { return &SourceLook{On: true, State: "Running", Since: &since} })
	defer stop()
	m.mu.Lock()
	m.srcWatchTick()
	asked := j.srcLookID != ""
	m.mu.Unlock()
	if !asked {
		t.Fatal("the watch did not ask")
	}
	c.waitFor("the warning", func() bool { return j.SrcStarted != nil })
	l := c.log(j)
	if !strings.Contains(l, "the source was started, not by hcimig (since about") || !strings.HasPrefix(j.Detail, "the source was started, not by hcimig") || j.State != "failed" || len(c.calls) != 0 {
		t.Fatalf("watch: %q %q\n%s", j.State, j.Detail, l)
	}
	// Given up: it runs, nothing to start again.
	if err := m.Action("watch", "stop", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.srcBackOnTick()
	if told(src, "start-source") != nil {
		t.Fatal("a source that runs is not started again")
	}
	// Asked again only after srcWatchEvery.
	m.srcWatchTick()
	m.mu.Unlock()
}

// The straight way: the cutover goes on at once after the final copy, so
// the source is not asked (no time added), and the record says what is
// known.
func TestStraightCutoverOffFirstNotSlowed(t *testing.T) {
	c := lookCase{newAddrCase(t), t}
	t0 := time.Now()
	j, src, _ := c.job("straight", "vmware", "", offFirstJob(false))
	if took := time.Since(t0); j.State != "done" || took > 2*time.Second || told(src, CmdSourceLook) != nil {
		t.Fatalf("straight: %q in %s, queue %+v", j.State, took, src.queue)
	}
	if l := c.log(j); !strings.Contains(l, "the cutover goes on at once after that copy") || j.OffBeforeFinal != "off" {
		t.Fatalf("straight record:\n%s", l)
	}
}

// A start long after the final copy (a group's turn, a long hand-over): the
// platform is asked first, in about the time of one platform call.
func TestLookBeforeAStartLongAfterTheCopy(t *testing.T) {
	c := lookCase{newAddrCase(t), t}
	m := c.m
	on := false
	j, src, _ := c.job("late", "vmware", heldAnswer, offFirstJob(false))
	stop := fakeLookReader(m, src, func() *SourceLook {
		return &SourceLook{On: on, State: map[bool]string{true: "poweredOn", false: "poweredOff"}[on]}
	})
	defer stop()
	m.mu.Lock()
	defer m.mu.Unlock()
	p := &Pass{Final: true, Start: time.Now().Add(-10 * time.Minute), Seconds: 60}
	t0 := time.Now()
	if m.srcLookBeforeStart(j, p, false) || j.srcLooked == nil || time.Since(t0) > 2*time.Second {
		t.Fatalf("off: should go on, looked %+v in %s", j.srcLooked, time.Since(t0))
	}
	if w := m.srcOffWord(j, false); !strings.Contains(w, "its platform said so at") {
		t.Fatalf("the line after a look: %q", w)
	}
	j.srcLooked, on = nil, true
	if !m.srcLookBeforeStart(j, p, false) || j.SourceHold == nil || j.SourceHold.Why != "ran" || j.State != "failed" {
		t.Fatalf("on: held as ran: %+v %q", j.SourceHold, j.State)
	}
}

// The source was shut down, or taken off the network, before a final copy that
// took long, and somebody put it back to work while that copy ran. Its reader had
// seen it off when the copy began. It is asked once more before the new VM starts:
// not beside a source at work. A platform that has no answer holds nothing back.
func TestASourceStartedWhileItsLongFinalCopyRuns(t *testing.T) {
	for _, c := range []struct {
		name, after string
		look        SourceLook
		state       string
	}{
		{"started", "shutdown", SourceLook{On: true, State: "poweredOn"}, "failed"},
		{"on the network", "disconnect", SourceLook{On: true, State: "poweredOn", Cards: true, CardsOn: []string{"Network adapter 1"}}, "failed"},
		{"still off", "shutdown", SourceLook{State: "poweredOff"}, "done"},
		{"no answer", "shutdown", SourceLook{Err: "connection refused"}, "done"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := newAgain(t, "vmware")
			a.with(func(*Manager) { a.j.setAfter(c.after) })
			defer fakeLookReader(a.m, a.src, func() *SourceLook { l := c.look; return &l })()
			a.do("cutover", "")
			off := Report{SourceOff: true}
			if c.after == "disconnect" {
				off = Report{SourceNetOff: &NetOff{Cards: []NetCard{{ID: "4000"}}}}
			}
			a.says(off)
			a.with(func(*Manager) {
				p := &a.j.Passes[len(a.j.Passes)-1]
				p.Start = p.Start.Add(-40 * time.Minute)
			})
			off.Done, off.Result, off.SourceDone = true, goodFinal(), map[bool]string{true: "off", false: "net-off"}[off.SourceOff]
			a.says(off)
			st, d := a.state()
			if started := len(a.drv.did("start")); st != c.state || started != map[bool]int{true: 1}[st == "done"] {
				t.Fatalf("%s %q; started %d times", st, d, started)
			}
			if st == "failed" && (a.j.SourceHold == nil || a.j.SourceHold.Why != "ran") {
				t.Fatalf("nobody was told why: %q", d)
			}
		})
	}
}

// A source that ran after the final copy: what a person is told to do then is
// something the manager takes. The new VM was switched to its own disk by the
// cutover that waits, so a new final copy cannot be ordered before that cutover is
// given up: an order to cut over again says so.
func TestTheWayToANewFinalCopyIsSaid(t *testing.T) {
	a := newAgain(t, "vmware")
	defer fakeLookReader(a.m, a.src, func() *SourceLook { return &SourceLook{On: true, State: "poweredOn"} })()
	a.do("cutover", "")
	a.says(Report{SourceOff: true})
	a.with(func(*Manager) {
		p := &a.j.Passes[len(a.j.Passes)-1]
		p.Start = p.Start.Add(-40 * time.Minute)
	})
	a.says(Report{SourceOff: true, Done: true, Result: goodFinal(), SourceDone: "off"})
	if st, d := a.state(); st != "failed" || !strings.Contains(d, "Give this cutover up and cut over again") {
		t.Fatalf("%s %q", st, d)
	}
	a.with(func(*Manager) { a.rcv.LastSeen = time.Now().Add(-time.Hour) }) // it is off, on its own disk
	if err := a.m.Action("db", "cutover", ""); err == nil || !strings.Contains(err.Error(), "Give that cutover up first") {
		t.Fatalf("cut over again: %v", err)
	}
	a.with(func(*Manager) {
		if a.j.SourceHold == nil {
			t.Fatal("the refused order ended the wait")
		}
	})
	a.do("stop", "")
	waitUntil(t, a.m, "the new VM's restart from the image", func() bool { return !a.j.GivenUpSwitched && a.j.busy == "" })
	a.with(func(*Manager) { a.rcv.LastSeen = time.Now() })
	a.do("cutover", "")
	if st, d := a.state(); st != "cutover" && !(st == "syncing" && a.j.ThenCutover) { // (the copy that compares comes first)
		t.Fatalf("%s %q", st, d)
	}
}
