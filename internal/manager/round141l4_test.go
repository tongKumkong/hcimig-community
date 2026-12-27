package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// L4 of the lab re-test of release 141: wording and small things.

// The moment of a group member's final copy keeps its seconds; the tenth
// comes after them, not after the zone ("21:07 UTC.0").
func TestMomentKeepsItsSeconds(t *testing.T) {
	at := time.Date(2026, 12, 10, 21, 7, 22, 400e6, time.UTC)
	if got := clockAtMS(at); got != "21:07:22.4 UTC" {
		t.Fatalf("moment: %q", got)
	}
}

// A time the manager wrote in UTC is shown in the zone of the view.
func TestLocalTimes(t *testing.T) {
	bkk := time.FixedZone("ICT", 7*3600)
	ref := time.Date(2026, 12, 11, 4, 10, 0, 0, bkk)
	for in, want := range map[string]string{
		"writes on the source paused since 21:07 UTC":                                   "writes on the source paused since 04:07 ICT (UTC+07:00)",
		"the moment is 21:07:22.4 UTC (writes paused)":                                  "the moment is 04:07:22.4 ICT (UTC+07:00) (writes paused)",
		"the new system itself reported to the manager at 2026-12-10 21:09 UTC (its..)": "the new system itself reported to the manager at 2026-12-11 04:09 ICT (UTC+07:00) (its..)",
		"retrying since 04:07 UTC+07:00":                                                "retrying since 04:07 ICT (UTC+07:00)",
		"from 21:19:31 to 21:20:28":                                                     "from 21:19:31 to 21:20:28", // no zone said: left
		"nothing to do":                                                                 "nothing to do",
	} {
		if got := LocalTimes(in, bkk, ref); got != want {
			t.Errorf("%q:\n got %q\nwant %q", in, got, want)
		}
	}
	// A time without a date near midnight is the one nearest to now.
	late := time.Date(2026, 12, 11, 0, 30, 0, 0, time.UTC)
	if got := LocalTimes("since 23:50 UTC", bkk, late); got != "since 06:50 ICT (UTC+07:00)" {
		t.Errorf("across midnight: %q", got)
	}
}

// The Thai report names the admin and the reason a machine counted as up
// in Thai, and its time in the report's zone.
func TestThaiGroupReportWords(t *testing.T) {
	w := reportWords["th"]
	if got := whoText("an admin", w); got != "ผู้ดูแลระบบ" {
		t.Errorf("by: %q", got)
	}
	if got := whoText("account noi", w); got != "บัญชี noi" {
		t.Errorf("account: %q", got)
	}
	if got := whoText("an admin", reportWords["en"]); got != "an admin" {
		t.Errorf("English stays: %q", got)
	}
	d := decisionText("2026-12-10 21:08:00Z an admin: give up", w, time.UTC)
	if strings.Contains(d, "an admin") {
		t.Errorf("decision: %q", d)
	}
	bkk := time.FixedZone("ICT", 7*3600)
	u := LocalTimes(upHowText("its system is up, as the check after its cutover found: the new system itself reported to the manager at 2026-12-10 21:09 UTC (its first-start script)", w), bkk, time.Now())
	if !strings.HasPrefix(u, "ระบบบูตขึ้นแล้ว") || strings.Contains(u, "21:09 UTC") || !strings.Contains(u, "2026-12-11 04:09 ICT") {
		t.Errorf("up: %q", u)
	}
}

// A machine that went back after a cutover that shut its source down: the
// hold of its writes is not a thing to look at.
func TestWentBackShutDownHoldsNoWrites(t *testing.T) {
	at := time.Now()
	r := &reportMachine{FinalOK: true, Steps: []reportStep{
		{At: at, Step: "source.freeze", Result: "ok"},
		{At: at.Add(time.Minute), Step: "power.source-off", Result: "ok"},
	}}
	w := reportWords["en"]
	p := &reportPage{reportView: reportView{M: r, w: w}, W: w}
	reportCtx{w: w, z: time.UTC}.changes(p)
	for _, c := range p.Changes {
		if c.What == w["p.chg.freeze"] && (c.Bold || c.Still != w["p.chg.released.off"]) {
			t.Fatalf("writes held: %+v", c)
		}
	}
}

// The snapshot of the final copy may still be being removed when the report is made: that
// is no reason to look at the source.
func TestReportSaysThatTheSnapshotIsBeingRemoved(t *testing.T) {
	made, gone := reportStep{Step: "source.snapshot", Result: "ok"}, reportStep{Step: "source.snapshot-remove", Result: "ok"}
	for _, c := range []struct {
		r    *reportMachine
		say  string
		bold bool
	}{
		{&reportMachine{FinalOK: true, Removing: true, Steps: []reportStep{made}}, "p.chg.going", false},
		{&reportMachine{FinalOK: true, Steps: []reportStep{made, gone}}, "p.chg.gone", false},
		{&reportMachine{FinalOK: true, Steps: []reportStep{made}}, "p.chg.notsaid", true},
	} {
		for _, lang := range []string{"en", "th"} {
			w := reportWords[lang]
			p := &reportPage{reportView: reportView{M: c.r, w: w}, W: w}
			reportCtx{w: w, z: time.UTC}.changes(p)
			if len(p.Changes) == 0 || p.Changes[0].Still != w[c.say] || w[c.say] == "" || p.Changes[0].Bold != c.bold {
				t.Errorf("%s, %s: %+v", lang, c.say, p.Changes)
			}
		}
	}
}

// The machine's own page gives the paused time the group report gives.
func TestMachinePageSaysHowLongWritesWerePaused(t *testing.T) {
	at := time.Date(2026, 12, 10, 21, 7, 22, 0, time.UTC)
	let := at.Add(64 * time.Second)
	j := &Job{Freeze: true, FinalMoment: &at, FinalLetGo: &let}
	if s := pausedSecs(j); s != 64 {
		t.Fatalf("paused: %v", s)
	}
	r := &reportMachine{Freeze: true, PausedSecs: pausedSecs(j), Steps: []reportStep{{At: at, Step: "source.freeze", Result: "ok"}}}
	w := reportWords["en"]
	p := &reportPage{reportView: reportView{M: r, w: w}, W: w}
	reportCtx{w: w, z: time.UTC}.options(p)
	for _, o := range p.Opts {
		if o.Opt == w["freeze"] {
			if !strings.Contains(o.What, "writes paused 1 min 4 s") {
				t.Fatalf("freeze row: %+v", o)
			}
			return
		}
	}
	t.Fatal("no freeze row")
}

// A source that went back is on again once its agent reports: the stale
// "THE SOURCE IS STILL OFF" goes.
func TestWentBackSourceSeenOnAgain(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	src := &Node{ID: "srcb", Secret: "s3cr3t-srcb", Name: "web1", Kind: "agent", JobID: "jb", Machine: &inventory.Machine{}}
	m.Nodes[src.ID] = src
	off := "THE SOURCE IS STILL OFF: it was shut down from inside for the cutover, and hcimig cannot start a machine that is off. Power it on by hand" // as earlier releases wrote it
	j := &Job{ID: "jb", Name: "web1", State: "failed", FailedStep: stepGoBack, SourceNode: src.ID,
		Back:   &WentBack{At: time.Now().Add(-time.Minute), VM: "the new VM was powered off", Source: off, ByHand: true},
		Detail: "went back after the cutover: the new VM was powered off. " + off + ". " + goBackAgain}
	m.Jobs[j.ID] = j
	m.mu.Unlock()
	if _, err := m.poll(src.ID, src.Secret, nil, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.Contains(j.Back.Source, "STILL OFF") || strings.Contains(j.Detail, "STILL OFF") || j.Back.ByHand || j.Back.SourceAt == nil {
		t.Fatalf("source on again:\n%+v\n%s", j.Back, j.Detail)
	}
}

// Installed again a second time with the same install command: the record
// says it is the same source again, as the first time.
func TestSecondReinstallSaysSameSource(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	code, _, err := m.makeCodeLocked("agent", "install command (test)", 24, 100, false)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	mac := []inventory.NIC{{Name: "eth0", MAC: "52:54:00:aa:bb:01"}}
	req := func() *RegisterReq {
		return &RegisterReq{Kind: "agent", Name: "app1", Machine: &inventory.Machine{MachineID: "dmi=app1", NICs: mac}}
	}
	n, err := m.registerWith(req(), "192.0.2.50:4000", code, false)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j := &Job{ID: "japp", Name: "app1", State: "failed", SourceNode: n.ID}
	m.Jobs[j.ID] = j
	n.JobID, n.LastSeen = j.ID, time.Now().Add(-time.Hour)
	m.mu.Unlock()
	n2, err := m.registerWith(req(), "192.0.2.50:4001", code, false)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if n2 != n {
		t.Fatalf("the same node: %s, %s", n.ID, n2.ID)
	}
	if !strings.Contains(strings.Join(j.Log, "\n"), "is this migration's source again") {
		t.Fatalf("the record must say it is the same source:\n%s", strings.Join(j.Log, "\n"))
	}
}

// A reader of a VM (read from outside, through its host) that its host
// started again is not "an agent installed again": nothing was installed
// (the lab, release 143, Hyper-V).
func TestReaderStartedAgainIsNotAnInstall(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	code, _, err := m.makeCodeLocked("agent", "host service (test)", 24, 100, false)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	mac := []inventory.NIC{{Name: "eth0", MAC: "52:54:00:aa:bb:02"}}
	req := func() *RegisterReq {
		return &RegisterReq{Kind: "agent", Name: "vm1", Via: "host-a", Machine: &inventory.Machine{NICs: mac}}
	}
	n, err := m.registerWith(req(), "192.0.2.60:4000", code, false)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j := &Job{ID: "jvm1", Name: "vm1", State: "failed", SourceNode: n.ID}
	m.Jobs[j.ID] = j
	n.JobID, n.LastSeen = j.ID, time.Now().Add(-time.Hour)
	m.mu.Unlock()
	if _, err := m.registerWith(req(), "192.0.2.60:4001", code, false); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	log := strings.Join(j.Log, "\n")
	if !strings.Contains(log, `the reader of "vm1" was started again by host-a and is this migration's source again`) || !strings.Contains(log, "Nothing was installed") || strings.Contains(log, "installed again") {
		t.Fatalf("the record of a reader started again:\n%s", log)
	}
	// The lab, 2026-12-11: "The next copy goes on from it", two lines
	// before the reader said it keeps nothing to go on from: the copy is
	// read through it, nothing more is promised.
	if !strings.Contains(log, "Nothing was installed. The next copy reads the source through it") || strings.Contains(log, "goes on from it") {
		t.Fatalf("the record of a reader started again:\n%s", log)
	}
}

// A source that has several entries of its name and cards (installed again
// more than once): the agent installed again is the source the unfinished
// migration waits for, every time, not whichever entry the map gives last.
func TestReinstallTakesTheSourceAMigrationWaitsFor(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	mach := func() *inventory.Machine {
		return &inventory.Machine{NICs: []inventory.NIC{{Name: "eth0", MAC: "52:54:00:aa:bb:03"}}}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for i, id := range []string{"n-old1", "n-done", "n-waits", "n-old2", "n-late"} {
		m.Nodes[id] = &Node{ID: id, Kind: "agent", Name: "app9", Machine: mach(), LastSeen: now.Add(time.Duration(i-10) * time.Hour)}
	}
	m.Nodes["n-late"].LastSeen = now // heard from last, no job
	m.Jobs["jdone"] = &Job{ID: "jdone", Name: "app9-a", State: "done", SourceNode: "n-done"}
	m.Nodes["n-done"].JobID = "jdone"
	m.Jobs["jwaits"] = &Job{ID: "jwaits", Name: "app9-b", State: "synced", SourceNode: "n-waits"}
	m.Nodes["n-waits"].JobID = "jwaits"
	r := &RegisterReq{Kind: "agent", Name: "app9", Machine: mach()}
	for i := 0; i < 200; i++ {
		if n := m.findNode(r, nil); n == nil || n.ID != "n-waits" {
			t.Fatalf("try %d: took %v, want the source of the unfinished migration", i, n)
		}
	}
	// No unfinished migration: the one with a job, then the one heard from last.
	m.Jobs["jwaits"].State = "done"
	delete(m.Jobs, "jdone")
	for i := 0; i < 200; i++ {
		if n := m.findNode(r, nil); n == nil || n.ID != "n-waits" {
			t.Fatalf("try %d: took %v, want the one that has a job", i, n)
		}
	}
	delete(m.Jobs, "jwaits")
	for i := 0; i < 200; i++ {
		if n := m.findNode(r, nil); n == nil || n.ID != "n-late" {
			t.Fatalf("try %d: took %v, want the one heard from last", i, n)
		}
	}
}
