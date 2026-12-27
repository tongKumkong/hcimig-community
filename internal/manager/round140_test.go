package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// Findings of the lab round of 2026-12-10 (lanes r139), one test each.

// M1: a source left running keeps hcimig until the new VM is started; a
// cutover that waits for a person (address, hook) does not take it away.
func TestKeptSourceAgentGoesAtTheEnd(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	answered := "answered 192.0.2.10#0=" + srcMAC + "@eth0"
	withAgent := func(j *Job, src *Node) { j.KeepAgent = false; src.AgentFiles = &inventory.AgentFiles{} }

	j, src, _ := c.job("held", "linux", answered, withAgent)
	m.mu.Lock()
	if j.SourceHold == nil || told(src, "uninstall") != nil {
		m.mu.Unlock()
		t.Fatalf("held: hcimig must stay on the source while the cutover waits: hold=%+v queue=%+v", j.SourceHold, src.queue)
	}
	m.mu.Unlock()
	if err := m.Action("held", "boot", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if j.State != "done" || told(src, "uninstall") == nil || j.AgentLater {
		m.mu.Unlock()
		t.Fatalf("after the start: %q queue=%+v later=%v", j.State, src.queue, j.AgentLater)
	}
	m.mu.Unlock()

	// A person starts the new VM on a destination without an API: hcimig is gone by then.
	for id, driver := range map[string]string{"clear": m.Dests["a"].Driver, "by-hand": "manual"} {
		m.mu.Lock()
		m.Dests["a"].Driver = driver
		m.mu.Unlock()
		j, src, _ = c.job(id, "linux", "clear 192.0.2.10#0=-", withAgent)
		m.mu.Lock()
		said := strings.Join(j.Log, "\n")
		if j.State != "done" || told(src, "uninstall") == nil || !strings.Contains(said, "removes itself from the source then") || strings.Contains(said, "stays on the source until the new VM is started") != (id == "clear") {
			t.Errorf("%s: %q queue=%+v\n%s", id, j.State, src.queue, said)
		}
		m.mu.Unlock()
	}
}

// M2: the agent installed again with a new code on the same machine is the
// same source, never a new one; a new node still finds a migration that
// went back by the machine identity recorded at its cutover.
func TestSameMachineAgain(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	defer m.mu.Unlock()
	mac := []inventory.NIC{{Name: "eth0", MAC: srcMAC}}
	old := &Node{ID: "old", Name: "web1", Kind: "agent", LastSeen: time.Now().Add(-time.Hour), JobID: "jw",
		Machine: &inventory.Machine{MachineID: "dmi=abc;mid=1", NICs: mac}}
	m.Nodes["old"] = old
	m.Jobs["jw"] = &Job{ID: "jw", Name: "web1", State: "failed", SourceNode: "old"}
	code := &enrolScope{how: "code"}
	r := &RegisterReq{Kind: "agent", Name: "web1-renamed", Machine: &inventory.Machine{MachineID: "dmi=abc;mid=1"}}
	if n := m.sameMachineAgain(r, code); n != old {
		t.Fatalf("same machine identity: %v", n)
	}
	r.Machine.MachineID = "dmi=other"
	if n := m.sameMachineAgain(r, code); n != nil {
		t.Fatal("another identity is another machine")
	}
	// An agent too old to say: name and card, after hcimig removed itself.
	old.Machine.MachineID = ""
	r = &RegisterReq{Kind: "agent", Name: "web1", Machine: &inventory.Machine{MachineID: "dmi=abc", NICs: mac}}
	if n := m.sameMachineAgain(r, code); n != nil {
		t.Fatal("name and card alone are not enough without a removal at a cutover")
	}
	old.Removal = &Removal{State: "removed", Job: "jw"}
	if n := m.sameMachineAgain(r, code); n != old {
		t.Fatal("name, card and a removal at a cutover: the same source")
	}
	if n := m.sameMachineAgain(r, &enrolScope{how: "agent-key"}); n != nil {
		t.Fatal("only for an install code")
	}
	old.LastSeen = time.Now()
	if n := m.sameMachineAgain(r, code); n != old || !n.online() {
		t.Fatal("one that may still run is found, and waited for (sameagain_test.go)")
	}

	// An image file: the same file with the same disk in it, under the same name; never
	// the computer that sends it, which is all that an older reader says.
	img := func(name, id string) *RegisterReq {
		return &RegisterReq{Kind: "agent", Name: name, Machine: &inventory.Machine{Platform: "image", MachineID: id}}
	}
	old.Name, old.LastSeen = "disk0", time.Now().Add(-time.Hour)
	for _, x := range []struct {
		was, id, name string
		same          bool
	}{
		{"dmi=pc;mid=7", "dmi=pc;mid=7", "disk0", false},
		{"dmi=pc;mid=7", "img=01", "disk0", false},
		{"img=01", "dmi=pc;mid=7", "disk0", false},
		{"img=01", "img=02", "disk0", false},
		{"img=01", "img=01", "db01", false},
		{"img=01", "img=01", "disk0", true},
	} {
		old.Machine = &inventory.Machine{Platform: "image", MachineID: x.was}
		if n := m.sameMachineAgain(img(x.name, x.id), code); (n == old) != x.same {
			t.Fatalf("%+v: %v", x, n)
		}
	}
	old.LastSeen = time.Now()
	if n := m.sameMachineAgain(img("disk0", "img=01"), code); n != old {
		t.Fatal("a reader of an image that was ended a moment ago is not waited for")
	}
	old.LastSeen = time.Now().Add(-time.Hour)
	old.Machine = &inventory.Machine{Platform: "linux", MachineID: "dmi=pc;mid=7"} // the computer's own source
	if n := m.sameMachineAgain(img("disk0", "dmi=pc;mid=7"), code); n != nil {
		t.Fatal("an image takes the place of the computer that sends it")
	}

	// The safety net.
	j := &Job{ID: "back", State: "failed", FailedStep: stepGoBack, Back: &WentBack{}, SourceNode: "gone", SrcMachineID: "dmi=x"}
	m.Jobs["back"] = j
	n := &Node{ID: "new", Kind: "agent", Machine: &inventory.Machine{MachineID: "dmi=x"}}
	m.Nodes["new"] = n
	m.adoptWentBack(n)
	if j.SourceNode != "new" || n.JobID != "back" {
		t.Fatalf("went back, same identity: source=%s job=%s", j.SourceNode, n.JobID)
	}
	// Not a PC made from the same disk image, whose board gives the same number.
	pc := func(id, disk, mac string) *Node {
		m.Nodes[id] = &Node{ID: id, Kind: "agent", Machine: &inventory.Machine{MachineID: "dmi=x", Disks: []inventory.Disk{{Serial: disk}}, NICs: []inventory.NIC{{MAC: mac}}}}
		return m.Nodes[id]
	}
	j.SourceNode = pc("pc1", "WD-WX11A1234567", "00:50:56:00:09:01").ID
	for _, x := range []struct {
		disk, mac, want string
	}{{"WD-WX11A7654321", "00:50:56:00:09:02", "pc1"}, {"WD-WX11A7654321", "00:50:56:00:09:01", "pc2"}, {"WD-WX11A1234567", "00:50:56:00:09:02", "pc2"}} {
		j.SourceNode = "pc1"
		m.adoptWentBack(pc("pc2", x.disk, x.mac))
		if j.SourceNode != x.want {
			t.Errorf("%+v: %s", x, j.SourceNode)
		}
	}
}

func TestReadMachineIDIsRecordedAtCutover(t *testing.T) {
	c := newAddrCase(t)
	j, _, _ := c.job("mid", "linux", "clear 192.0.2.10#0=-", func(j *Job, src *Node) { src.Machine.MachineID = "dmi=u"; c.m.cutoverBegins(j) })
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	if j.SrcMachineID != "dmi=u" || len(j.SrcAddrsCut) != 1 || j.SrcAddrsCut[0][0] != "192.0.2.10/24" {
		t.Fatalf("recorded at the cutover: id=%q addrs=%v", j.SrcMachineID, j.SrcAddrsCut)
	}
}

// M4 and M10: the source answered and was shut down next: the record says
// the look was not repeated; the hand-off says what it was before the
// final copy.
func TestAddressOnTheSourcesWord(t *testing.T) {
	oldWait, oldPoll, oldAgent := SourceOffWait, sourceOffPoll, AgentHeadStart
	SourceOffWait, sourceOffPoll, AgentHeadStart = 60*time.Millisecond, 2*time.Millisecond, map[string]time.Duration{"linux": 20 * time.Millisecond}
	defer func() { SourceOffWait, sourceOffPoll, AgentHeadStart = oldWait, oldPoll, oldAgent }()
	c := newAddrCase(t)
	j, _, _ := c.job("shut", "linux", "answered 192.0.2.10#0="+srcMAC+"@eth0", func(j *Job, _ *Node) { j.ShutdownSrc = true; saysOff(c.m, j) })
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	l := strings.Join(j.Log, "\n")
	if j.State != "done" || !strings.Contains(l, addrOnWord) {
		t.Fatalf("%q\n%s", j.State, l)
	}
	// The manager had reached the source at that address, and got no answer there when it was off: looked again.
	for _, x := range []struct {
		was, now, addr string
		again          bool
	}{{"accepted", "none", "192.0.2.10", true}, {"refused", "none", "192.0.2.10", true}, {"none", "none", "192.0.2.10", false}, {"accepted", "refused", "192.0.2.10", false}, {"accepted", "none", "192.0.2.11", false}} {
		j.AddrSrcSeen, j.AnswerBefore, j.AnswerBetween, j.Log = true, &AnswerLook{Addr: x.addr, How: x.was}, &AnswerLook{Addr: x.addr, How: x.now}, nil
		c.m.addrOnWordLine(j)
		if l := strings.Join(j.Log, "\n"); strings.Contains(l, addrAgainWord) != x.again || strings.Contains(l, addrOnWord) == x.again {
			t.Fatalf("%+v: %s", x, l)
		}
	}
	c.m.mu.Unlock()
	j, _, _ = c.job("first", "vmware", "clear 192.0.2.10#0=-", func(j *Job, _ *Node) { j.ShutdownSrc, j.SrcOffFirst = true, true })
	c.m.mu.Lock()
	if h := c.m.handoffOf(j); j.State != "done" || j.SrcOffFirst || h.Source.BeforeFinal != "off" {
		t.Fatalf("shut down before the final copy, said after the cutover: %q first=%v %+v", j.State, j.SrcOffFirst, h.Source)
	}
}

// M6: the check after the cutover asks the address the source had at the
// cutover, not the one it reports after it was started again elsewhere.
func TestCheckUsesTheCutoverAddress(t *testing.T) {
	c := newAddrCase(t)
	j, src, _ := c.job("moved", "linux", "clear 192.0.2.10#0=-", func(j *Job, _ *Node) { c.m.cutoverBegins(j) })
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	src.Machine.NICs[0].Addrs = []string{"198.51.100.7/24"}
	if got := c.m.cutIPs(j); len(got) != 1 || got[0] != "192.0.2.10" {
		t.Fatalf("addresses at the cutover: %v", got)
	}
}

// M7 and M8: a start on a person's word makes the check "look" and is not
// counted in the cutover's time; M11: the list says the cutover waits.
func TestStartedAnywayIsLookAndNotCounted(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	j, src, _ := c.job("any", "linux", "answered 192.0.2.10#0="+srcMAC+"@eth0", nil)
	m.mu.Lock()
	if got := jobCause(j, src, m.Dests["a"], "failed", m.rowContext()); got != "failed:address.look" || !strings.Contains(causeText(got), "waits for a person") || causeParts(got).Key != "cause.held.address" {
		m.mu.Unlock()
		t.Fatalf("the list's cause of a held cutover: %q", got)
	}
	j.SourceHold.At = time.Now().Add(-5 * time.Minute)
	j.Passes[len(j.Passes)-1].Start = time.Now().Add(-6 * time.Minute)
	m.mu.Unlock()
	if err := m.Action("any", "boot", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p := j.Passes[len(j.Passes)-1]
	if j.Check == nil || j.Check.row(rowAddr) == nil || j.Check.row(rowAddr).State != rowLook {
		t.Fatalf("the check after a start on a person's word: %+v", j.Check)
	}
	if p.Held < 290 || p.Cutover <= 0 || p.Cutover > 120 {
		t.Fatalf("held %.0f s, cutover %.0f s", p.Held, p.Cutover)
	}
	if !strings.Contains(strings.Join(j.Log, "\n"), "not counted:") {
		t.Fatal("the record says what was not counted")
	}
}

// M8: "writes on the source held" runs from the freeze to the thaw.
func TestFreezeHeldUntilThaw(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	ev := func(step string, at time.Time, ms int64) trace.Event {
		return trace.Event{Pass: 3, Step: step, Ph: trace.PhOK, Role: "source", T: at, DurMS: ms}
	}
	steps := cutoverSteps([]trace.Event{ev("source.freeze", t0.Add(2*time.Second), 2000), ev("source.thaw", t0.Add(14500*time.Millisecond), 10)}, 3)
	if len(steps) != 2 || steps[0].Seconds < 14 || steps[0].Seconds > 15 {
		t.Fatalf("held: %+v", steps)
	}
}

// M5: going back says that hcimig was removed, and takes the reader's
// word when it brought the source back.
func TestGoBackSourceWords(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s", Kind: "agent", Removal: &Removal{State: "removed", Job: "gb"}}
	j := &Job{ID: "gb"}
	if !agentRemovedBy(src, j) {
		t.Fatal("removed at this cutover")
	}
	j.KeepAgent = true
	if agentRemovedBy(src, j) {
		t.Fatal("kept as asked")
	}
	j = &Job{ID: "gb", State: "failed", FailedStep: stepGoBack, ShutdownSrc: true, Back: &WentBack{Source: "was told (the record says whether it did)"}}
	j.Detail = "went back: " + j.Back.Source
	e := &trace.Event{Step: "power.source-on", Role: "source", Ph: trace.PhOK, T: time.Now()}
	if !m.backSourceEvent(j, e) || j.Back.ByHand || j.Back.SourceAt == nil || !strings.Contains(j.Back.Source, "The source VM was started again at ") || !strings.Contains(j.Detail, "The source VM was started again at ") {
		t.Fatalf("taken: %+v %q", j.Back, j.Detail)
	}
	e.Ph, e.Err = trace.PhFail, "no such VM"
	if !m.backSourceEvent(j, e) || !j.Back.ByHand || !strings.Contains(j.Back.Source, "no such VM") {
		t.Fatalf("failed: %+v", j.Back)
	}
	// The lab, release 148: a person had started the source by hand after
	// the cutover; the reader found it running and started nothing.
	j.Back.Source = "was told (the record says whether it did)"
	j.Detail = "went back: " + j.Back.Source
	e = &trace.Event{Step: "power.source-on", Role: "source", Ph: trace.PhOK, T: time.Now(), F: trace.F{"was_running": true}}
	if !m.backSourceEvent(j, e) || j.Back.ByHand || !strings.Contains(j.Back.Source, "The source VM was running already when you went back, not started by hcimig: nothing was started") || strings.Contains(j.Back.Source, "was started again") {
		t.Fatalf("running already: %+v", j.Back)
	}
	e.F = trace.F{"already_connected": true}
	if !m.backSourceEvent(j, e) || !strings.Contains(j.Back.Source, "network cards were connected already when you went back, not by hcimig: nothing was changed") {
		t.Fatalf("connected already: %+v", j.Back)
	}
	// The report's fact says it too.
	fs := trailFacts([]trace.Event{{Pass: 1, Step: "power.source-on", Ph: trace.PhOK, Role: "source", T: time.Now(), F: trace.F{"was_running": true}}}, 1, time.Time{})
	if len(fs) != 1 || fs[0].Step != "power.source-wasback" {
		t.Fatalf("report fact: %+v", fs)
	}
}

// M9: a source its platform lists as powered off is not said to run.
func TestSourceOffWords(t *testing.T) {
	for _, p := range []string{"poweredOff", "stopped"} {
		if !srcOff(p) {
			t.Fatal(p)
		}
	}
	if srcOff("poweredOn") || srcOff("") {
		t.Fatal("running or not known")
	}
}
