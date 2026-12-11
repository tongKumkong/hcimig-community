package manager

import (
	"errors"
	"strings"
	"testing"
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
	if err := m.Action(gone.ID, "go-back", "gone"); err == nil || !strings.Contains(err.Error(), "no longer knows this machine's source") {
		t.Fatalf("a source hcimig no longer knows: %v", err)
	}
	if err := m.Action(og.ID, "go-back", "og"); err == nil || !strings.Contains(err.Error(), "no longer on its platform") {
		t.Fatalf("a source that is gone from its platform: %v", err)
	}
	for _, typed := range []string{"", "A", "b"} {
		if err := m.Action("a", "go-back", typed); err == nil || !strings.Contains(err.Error(), "give the machine's name (a)") {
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
		!strings.Contains(b.Source, "told to start the source VM again") || b.Check != checkPending {
		t.Fatalf("the record of the going back: %+v (stopped %d)", b, r.stopped)
	}
	if c := lastCmdLocked(src); c.Cmd != "start-source" || c.Job != "a" {
		t.Fatalf("the reader's order: %+v", c)
	}
	if j.State != "failed" || j.FailedStep != stepGoBack || !j.Passes[len(j.Passes)-1].GivenUp || j.Check != nil || j.Tools != "" || m.checkOpen["a"] ||
		!strings.Contains(j.Detail, "restart the new VM from the hcimig image") || !strings.Contains(j.Detail, "on its disks only") {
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
	if err == nil || !strings.Contains(err.Error(), "a person went back after this machine's cutover") {
		t.Fatalf("starting the new VM from the old copy: %v", err)
	}
	if err := m.Action("a", "go-back", "a"); err == nil {
		t.Fatal("going back twice")
	}
	m.mu.Lock()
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
		vmSays  string
		stopped int
	}
	cases := []tc{
		{id: "keep", reader: true, after: "keep", says: "Nothing was done to the source at the cutover", stopped: 1},
		{id: "shut-agent", after: "shutdown", byHand: true, says: "hcimig cannot start a machine that is off. Power it on by hand", stopped: 1},
		{id: "shut-silent", reader: true, after: "shutdown", mod: func(_ *Job, src *Node) { src.LastSeen = src.LastSeen.Add(-1e12) }, byHand: true, says: "its reader is not reporting", stopped: 1},
		{id: "disc", reader: true, after: "disconnect", mod: func(j *Job, _ *Node) { j.SrcNetCards = []NetCard{{ID: "4000"}, {ID: "4001"}} }, cmd: "reconnect-source",
			says: "connect again the 2 network card(s)", stopped: 1},
		{id: "disc-nocards", reader: true, after: "disconnect", byHand: true, says: "no record of which of its network cards", stopped: 1},
		{id: "disc-agent", after: "disconnect", byHand: true, says: "Enable them on its own console by hand", stopped: 1},
		{id: "image", after: "shutdown", mod: func(_ *Job, src *Node) { src.Machine.BootImage = true }, byHand: true, says: "Start it from its own disk by hand", stopped: 1},
		{id: "svc", reader: true, after: "keep", mod: func(j *Job, _ *Node) { j.SvcLeftStopped = []string{"MSSQLSERVER"} }, byHand: true, says: "start them by hand (MSSQLSERVER)", stopped: 1},
		{id: "hand", reader: true, after: "shutdown", mod: func(j *Job, _ *Node) { j.Destination = "hand" }, cmd: "start-source",
			vmSays: "the new VM was NOT powered off by hcimig", stopped: 0},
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
		if b == nil || b.ByHand != c.byHand || !strings.Contains(b.Source, c.says) {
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
		if c.byHand != (logCount(j, "by hand") > 0) && c.id != "hand" {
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
	if m.Waves["w"].Hold != nil || logCount(j, "wave w is no longer held: a person went back") != 1 || j.Back.Check != checkLook || !strings.Contains(j.Back.Why, "NOT given back") {
		t.Fatalf("after going back: %+v %+v", m.Waves["w"].Hold, j.Back)
	}
}
