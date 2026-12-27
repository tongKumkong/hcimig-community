package manager

import (
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// Going back after a cutover is a person's action: refused where there is
// nothing to go back to, and without the machine's name typed; the new VM
// is powered off FIRST, and when the platform refuses that, nothing else
// is done.
func TestGoBackRefusalsAndOrder(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	src := r.source("src-a", "192.0.2.80", true, "Windows Server 2019")
	j := r.cut(t, "a", "", func(j *Job) { j.SourceAfter = "shutdown" })
	notDone := &Job{ID: "nd", Name: "nd", State: "synced"}
	m.Jobs["nd"] = notDone
	gone := r.cut(t, "gone", "", func(j *Job) { j.SourceNode = "nobody" })
	r.source("src-og", "", true, "Windows Server 2019")
	og := r.cut(t, "og", "", func(j *Job) { j.Origin = &Origin{Gone: true} })
	sent := len(src.queue) // what the cutover itself told the source
	m.mu.Unlock()

	if err := m.Action("nd", "go-back", "nd"); err == nil || !strings.Contains(err.Error(), "no finished cutover") {
		t.Fatalf("a machine that is not cut over: %v", err)
	}
	if err := m.Action(gone.ID, "go-back", "gone"); err == nil || !strings.Contains(err.Error(), "source was removed from hcimig") {
		t.Fatalf("a source hcimig no longer knows: %v", err)
	}
	if err := m.Action(og.ID, "go-back", "og"); err == nil || !strings.Contains(err.Error(), "no longer on its platform") {
		t.Fatalf("a source that is gone from its platform: %v", err)
	}
	for _, typed := range []string{"", "A", "b"} {
		if err := m.Action("a", "go-back", typed); err == nil || !strings.Contains(err.Error(), "type the machine's name (a) to confirm") {
			t.Fatalf("typed %q: %v", typed, err)
		}
	}
	if r.stopped != 0 || len(src.queue) != sent || j.State != "done" {
		t.Fatal("a refused going back changed something")
	}

	// The platform refuses the power-off: the source is NOT brought back.
	r.stopErr = errors.New("HCI is busy")
	err := m.Action("a", "go-back", "a")
	if err == nil || !strings.Contains(err.Error(), "could not be powered off: HCI is busy") || !strings.Contains(err.Error(), "the source is left as it is") {
		t.Fatalf("power-off refused: %v", err)
	}
	m.mu.Lock()
	if j.State != "done" || j.Back != nil || j.Check == nil || len(src.queue) != sent || logCount(j, "nothing else was done") != 1 {
		t.Fatalf("after a refused power-off: state %s back %+v queue %d", j.State, j.Back, len(src.queue))
	}
	m.mu.Unlock()

	// It works: the new VM off, then the source started by its reader; the
	// machine is one whose cutover did not happen, ready for a new one.
	r.stopErr = nil
	if err := m.Action("a", "go-back", "a"); err != nil {
		t.Fatal(err)
	}
	m.noteCutoverBy("a", "go-back", "a", "ann")
	m.mu.Lock()
	defer m.mu.Unlock()
	b := j.Back
	if r.stopped != 1 || b == nil || b.ByHand || b.By != "ann" || !strings.Contains(b.VM, "powered off through its platform (not deleted") ||
		!strings.Contains(b.Source, "The source VM is started again through its platform") || b.Check != checkPending {
		t.Fatalf("the record of the going back: %+v (stopped %d)", b, r.stopped)
	}
	if c := lastCmdLocked(src); c.Cmd != "start-source" || c.Job != "a" {
		t.Fatalf("the reader's order: %+v", c)
	}
	if j.State != "failed" || j.FailedStep != stepGoBack || !j.Passes[len(j.Passes)-1].GivenUp || j.Check != nil || j.Tools != "" || m.checkOpen["a"] ||
		!strings.Contains(j.Detail, "start the new VM from the boot image again") || !strings.Contains(j.Detail, "on its disks only. The next copy overwrites it") {
		t.Fatalf("the machine after going back: state %s step %s detail %q", j.State, j.FailedStep, j.Detail)
	}
	if j.VM == nil {
		t.Fatal("the new VM is never deleted by going back")
	}
	if logCount(j, "going back was chosen by ann") != 1 || logCount(j, "stays on the new VM only") != 2 { // said at each try: the refused one and this one
		t.Fatalf("the record: %v", j.Log)
	}
	// The row: a person's turn, with its own words, not "the new VM does
	// not report".
	row := m.jobRow(j, m.rowContext())
	if row.Status != "failed" || row.Cause != "went-back" || row.Turn != "you" || causeText("went-back") == "went-back" {
		t.Fatalf("the row: %+v", row)
	}
	m.mu.Unlock()
	// The old copy is not started again; a second going back has nothing to undo.
	err = m.Action("a", "boot", "")
	if err == nil || !strings.Contains(err.Error(), "somebody went back to the source, and it has worked on since") {
		t.Fatalf("starting the new VM from the old copy: %v", err)
	}
	if err := m.Action("a", "go-back", "a"); err == nil {
		t.Fatal("going back twice")
	}
	m.mu.Lock()
}

// hcimig is not signed in to the new VM's platform (the manager was started again without
// its password): the new VM may run, and the source is not started beside it. Asked for
// again soon after, the person has shut it down there, as they were told.
func TestGoBackWithoutThePlatform(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	src := r.source("src-a", "192.0.2.80", true, "Windows Server 2019")
	j := r.cut(t, "a", "", func(j *Job) { j.SourceAfter = "shutdown" })
	sent := len(src.queue)
	was := m.Dests[j.Destination]
	m.Dests[j.Destination] = &Destination{Name: was.Name, Driver: was.Driver, Params: map[string]string{"connection": "hci1"}}
	m.Conns["hci1"] = &Connection{Name: "hci1", Kind: "hci"}
	m.mu.Unlock()
	back := func() error { return m.Action("a", "go-back", "a") }
	if err := back(); err == nil || !strings.Contains(err.Error(), "could not be powered off: sign in to hci1 again") || !strings.Contains(err.Error(), "the source is left as it is. Shut the new VM down on the platform") {
		t.Fatalf("not signed in there: %v", err)
	}
	m.mu.Lock()
	if j.State != "done" || j.Back != nil || len(src.queue) != sent {
		t.Fatalf("the source is brought back beside a new VM that may run: state %s, orders %+v", j.State, src.queue)
	}
	j.giveUpAsked = time.Now().Add(-giveUpAgain - time.Minute)
	m.mu.Unlock()
	if back() == nil {
		t.Fatal("an answer of long ago counts as one of now")
	}
	if err := back(); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := lastCmdLocked(src); c.Cmd != "start-source" || !strings.Contains(j.Back.VM, "could not reach the destination") || r.stopped != 0 {
		t.Fatalf("the source after the person's second word: %+v, %+v", c, j.Back)
	}
}

// What is done to the source, by how the cutover took it off; where
// hcimig cannot do it, the words say what a person must do.
func TestGoBackSourceByHowItWasTakenOff(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	type tc struct {
		id      string
		reader  bool
		after   string
		mod     func(j *Job, src *Node)
		cmd     string
		byHand  bool
		says    string
		not     string
		vmSays  string
		stopped int
	}
	cases := []tc{
		{id: "keep", reader: true, after: "keep", says: "Nothing was done to the source at the cutover", stopped: 1},
		{id: "shut-agent", after: "shutdown", byHand: true, says: "hcimig cannot start a machine that is off. Start it yourself" + agentGoneSaid, stopped: 1},
		{id: "shut-agent-kept", after: "shutdown", mod: func(j *Job, _ *Node) { j.KeepAgent = true }, byHand: true, says: "Start it yourself", not: agentGoneSaid, stopped: 1},
		{id: "shut-silent", reader: true, after: "shutdown", mod: func(_ *Job, src *Node) { src.LastSeen = src.LastSeen.Add(-1e12) }, byHand: true, says: "its reader is not reporting in", stopped: 1},
		{id: "disc", reader: true, after: "disconnect", mod: func(j *Job, _ *Node) { j.SrcNetCards = []NetCard{{ID: "4000"}, {ID: "4001"}} }, cmd: "reconnect-source",
			says: "network cards that were disconnected (2) are connected again", stopped: 1},
		{id: "disc-nocards", reader: true, after: "disconnect", byHand: true, says: "no record of which of its network cards", stopped: 1},
		{id: "disc-agent", after: "disconnect", byHand: true, says: "another Linux: restart it)" + agentGoneSaid, stopped: 1},
		{id: "image", after: "shutdown", mod: func(_ *Job, src *Node) { src.Machine.BootImage = true }, byHand: true, says: "Start it from its own disk", stopped: 1},
		{id: "svc", reader: true, after: "keep", mod: func(j *Job, _ *Node) { j.SvcLeftStopped = []string{"MSSQLSERVER"} }, byHand: true, says: "start them yourself (MSSQLSERVER)", stopped: 1},
		{id: "hand", reader: true, after: "shutdown", mod: func(j *Job, _ *Node) { j.Destination = "hand" }, cmd: "start-source",
			vmSays: "did not power the new VM off", stopped: 0},
	}
	for _, c := range cases {
		m.mu.Lock()
		src := r.source("src-"+c.id, "192.0.2.90", c.reader, "Windows Server 2019")
		j := r.cut(t, c.id, "", func(j *Job) {
			j.SourceAfter = c.after
			if c.mod != nil {
				c.mod(j, src)
			}
		})
		was, q0 := r.stopped, len(src.queue) // q0: what the cutover itself told the source
		m.mu.Unlock()
		if err := m.Action(c.id, "go-back", c.id); err != nil {
			t.Fatalf("%s: %v", c.id, err)
		}
		m.mu.Lock()
		b := j.Back
		if b == nil || b.ByHand != c.byHand || !strings.Contains(b.Source, c.says) || c.not != "" && strings.Contains(b.Source, c.not) {
			t.Fatalf("%s: %+v, want by hand %v with %q", c.id, b, c.byHand, c.says)
		}
		var sent Command
		if len(src.queue) > q0 {
			sent = src.queue[len(src.queue)-1]
		}
		if sent.Cmd != c.cmd || len(src.queue) > q0+1 {
			t.Fatalf("%s: the source was sent %q (%d orders), want %q", c.id, sent.Cmd, len(src.queue)-q0, c.cmd)
		}
		if c.cmd == "reconnect-source" && len(sent.Cards) != 2 {
			t.Fatalf("%s: exactly the cards that were disconnected: %+v", c.id, sent.Cards)
		}
		if r.stopped-was != c.stopped || c.vmSays != "" && !strings.Contains(b.VM, c.vmSays) {
			t.Fatalf("%s: the new VM: %q (powered off %d times)", c.id, b.VM, r.stopped-was)
		}
		if logCount(j, c.says) == 0 {
			t.Fatalf("%s: the record: %v", c.id, j.Log)
		}
		if j.State != "failed" || j.FailedStep != stepGoBack {
			t.Fatalf("%s: state %s", c.id, j.State)
		}
		m.mu.Unlock()
	}
}

// Going back ends the hold its machine put on a wave.
func TestGoBackEndsTheWaveHold(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	m.Waves = map[string]*Wave{"w": {Name: "w"}}
	m.Jobs["rest"] = &Job{ID: "rest", Name: "rest", Wave: "w", State: "synced"}
	r.source("src-bad", "", true, "Windows Server 2019")
	j := r.cut(t, "bad", "[finalize] RESULT network=not-restored (no card found)", func(j *Job) { j.Wave = "w" })
	if m.Waves["w"].Hold == nil {
		t.Fatal("not held")
	}
	m.mu.Unlock()
	if err := m.Action("bad", "go-back", "bad"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Waves["w"].Hold != nil || logCount(j, "wave w is no longer held: a person went back") != 1 || j.Back.Check != checkLook || !strings.Contains(j.Back.Why, "were not given back") {
		t.Fatalf("after going back: %+v %+v", m.Waves["w"].Hold, j.Back)
	}
}

// A Windows that was away from its domain for more than a day may have lost
// it: its new VM is the same computer there and may have changed the
// password of the account.
func TestGoBackSaysTheDomainAccount(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) *Job {
		return &Job{Name: "pc01", Passes: []Pass{{Final: true, OK: true, Start: now.Add(-d), Seconds: 60}}}
	}
	src := func(os, domain string) *Node { return &Node{Machine: &inventory.Machine{OS: os, Domain: domain}} }
	const win, week = "Windows Server 2019 Standard", 7 * 24 * time.Hour
	if s := domainTrust(ago(3*week), src(win, "CORP"), now); !strings.Contains(s, "in the domain CORP") || !strings.Contains(s, `-Repair -Credential CORP\administrator`) {
		t.Errorf("a member of CORP, after three weeks: %q", s)
	}
	// A VM read through its platform: nobody could say whether it is in one.
	if s := domainTrust(ago(week), src("Microsoft Windows 10 (64-bit)", ""), now); !strings.HasPrefix(s, "If the source is a member of a domain") {
		t.Errorf("not known: %q", s)
	}
	dc := ago(week)
	dc.GuestRoles = &GuestRoles{Roles: []inventory.Role{{Kind: inventory.RoleDC}}}
	for what, s := range map[string]string{
		"back within the day": domainTrust(ago(2*time.Hour), src(win, "CORP"), now),
		"in no domain":        domainTrust(ago(week), src(win, inventory.NoDomain), now),
		"a Linux":             domainTrust(ago(week), src("Ubuntu 22.04", ""), now),
		"a domain controller": domainTrust(dc, src(win, "CORP"), now),
		"no source any more":  domainTrust(ago(week), nil, now),
		"nothing known of it": domainTrust(ago(week), &Node{}, now),
	} {
		if s != "" {
			t.Errorf("%s: %q", what, s)
		}
	}
}

// Going back while the source's own agent reports: it is not said to be off.
func TestGoingBackToASourceThatReports(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	for _, c := range []struct {
		id, after string
		since     time.Duration // the new VM's start
		says      string
		byHand    bool
	}{
		{"net-on", "disconnect", 20 * time.Minute, "The source is on again: hcimig's agent on it reports.", false},
		{"power-on", "shutdown", 20 * time.Minute, "The source is on again: hcimig's agent on it reports.", false},
		{"just-off", "disconnect", 20 * time.Second, "The source is still off the network", true},
	} {
		m.mu.Lock()
		src := r.source("src-"+c.id, "192.0.2.90", false, "Oracle Linux 9")
		j := r.cut(t, c.id, "", func(j *Job) { j.SourceAfter = c.after })
		j.Check.Since, src.LastSeen = time.Now().Add(-c.since), time.Now()
		m.mu.Unlock()
		if err := m.Action(c.id, "go-back", c.id); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if b := j.Back; !strings.HasPrefix(b.Source, c.says) || b.ByHand != c.byHand {
			t.Errorf("%s: by hand %v, %q", c.id, b.ByHand, b.Source)
		}
		m.mu.Unlock()
	}
}
