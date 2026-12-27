package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// F5a, the lab, release 145: a cutover of a VM that was powered off, its
// source set to be left as it is, said "the machine keeps running" and,
// after the start, "the source keeps running, so both run it now". When
// hcimig knows the source is off, the record says so.
func TestASourceKnownOffIsNotSaidToRun(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s", Name: "s", Kind: "agent", VMRef: "vm-s", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "vmware"}}
	m.Nodes[src.ID] = src
	j := &Job{ID: "j", Name: "j", SourceNode: src.ID, SourceAfter: "keep", State: "done", StartDest: true, VM: &dest.VM{ID: "1", Name: "j"}}
	m.Jobs["j"] = j
	if got := m.srcMeanwhile(j); got != "the machine keeps running" {
		t.Errorf("nothing known: %q", got)
	}
	j.srcLooked = &SourceLook{On: false, State: "poweredOff", At: time.Now()}
	if got := m.srcMeanwhile(j); strings.Contains(got, "keeps running") || !strings.Contains(got, "the source is off") {
		t.Errorf("looked at, off: %q", got)
	}
	m.checkBegin(j, nil, true)
	if l := strings.Join(j.Log, "\n"); strings.Contains(l, "both run it now") || !strings.Contains(l, "runs on the new VM too") {
		t.Errorf("the note after the start:\n%s", l)
	}
	// Seen running since: it runs.
	j.SrcStarted = &SrcStarted{Seen: time.Now()}
	if got := m.srcMeanwhile(j); got != "the machine keeps running" {
		t.Errorf("started since: %q", got)
	}
}

// A machine that was started from the hcimig image runs that, and not its own
// system: nothing runs twice (the lab, 2026-12-25, a Windows Server 2003).
func TestASourceOnTheBootImageDoesNotRunItsOwnJobs(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, image := range []bool{false, true} {
		m.Nodes["s"] = &Node{ID: "s", Name: "s", Kind: "agent", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "windows", BootImage: image}}
		j := &Job{ID: "j", Name: "j", SourceNode: "s", SourceAfter: "keep", State: "done", StartDest: true, VM: &dest.VM{ID: "1", Name: "j"}}
		m.Jobs["j"] = j
		m.checkBegin(j, nil, true)
		if l := strings.Join(j.Log, "\n"); strings.Contains(l, "both run it now") == image || !strings.Contains(l, "runs on the new VM too") {
			t.Errorf("from the image %v:\n%s", image, l)
		}
	}
}

// D2, the lab, release 146: after a restart of the manager nobody had
// listed the connection's VMs, and the compare before a cutover said "the
// machine keeps running" of a VM its own reader had just read without a
// snapshot because it was off. The reader's word on the power is kept
// with the source (and over a restart) and the newest word counts.
func TestTheReadersWordOnThePowerIsKept(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	src := &Node{ID: "s", Name: "s", Kind: "agent", Secret: "sec", Conn: "vc", VMRef: "vm-s", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "vmware"}}
	m.Nodes[src.ID] = src
	j := &Job{ID: "j", Name: "j", SourceNode: src.ID, State: "synced", PassNo: 3}
	m.Jobs["j"] = j
	m.mu.Unlock()
	if err := m.report("s", "sec", &Report{Job: "j", Pass: 3, SourcePower: "off", SourcePowerAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if got := m.srcMeanwhile(j); !strings.Contains(got, "the source is off") {
		t.Errorf("the reader said off: %q", got)
	}
	b, _ := json.Marshal(src)
	var back Node
	json.Unmarshal(b, &back)
	if back.Power != "off" || back.PowerAt.IsZero() {
		t.Errorf("not kept over a restart: %s", b)
	}
	// A listing taken after it that says the VM runs is newer: it runs.
	m.lists.mu.Lock()
	if m.lists.m == nil {
		m.lists.m = map[string]*listing{}
	}
	m.lists.m["vc"] = &listing{At: time.Now(), Rows: []vmRow{{Ref: "vm-s", Name: "s", Power: "poweredOn"}}, byRef: map[string]int{"vm-s": 0}}
	m.lists.mu.Unlock()
	if got := m.srcMeanwhile(j); got != "the machine keeps running" {
		t.Errorf("a newer listing says it runs: %q", got)
	}
}

// C1, the lab, release 146: what an earlier cutover saw of its source (it
// was started outside hcimig while that cutover waited, then the machine
// went back) belongs to that cutover. The compare before the next cutover
// said "the machine keeps running" of a source its operator had just
// stopped and its platform lists as off.
func TestAnEarlierCutoversStartIsNotThisOnes(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s", Name: "s", Kind: "agent", Conn: "vc", VMRef: "vm-s", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "vmware"}}
	m.Nodes[src.ID] = src
	m.lists.mu.Lock()
	if m.lists.m == nil {
		m.lists.m = map[string]*listing{}
	}
	m.lists.m["vc"] = &listing{At: time.Now(), Rows: []vmRow{{Ref: "vm-s", Name: "s", Power: "poweredOff"}}, byRef: map[string]int{"vm-s": 0}}
	m.lists.mu.Unlock()
	asked := time.Now().Add(-2 * time.Hour)
	j := &Job{ID: "j", Name: "j", SourceNode: src.ID, State: "synced", CutoverAsked: &asked,
		Passes:     []Pass{{Start: asked.Add(time.Minute), Final: true, OK: true, GivenUp: true}, {Start: time.Now().Add(-time.Hour), OK: true}},
		SrcStarted: &SrcStarted{Seen: asked.Add(10 * time.Minute)}}
	m.Jobs["j"] = j
	if got := m.srcMeanwhile(j); strings.Contains(got, "keeps running") || !strings.Contains(got, "the source is off") {
		t.Errorf("after the earlier cutover was given up: %q", got)
	}
	// A cutover asked for since: its own state counts again.
	now := time.Now()
	j.CutoverAsked = &now
	if got := m.srcMeanwhile(j); got != "the machine keeps running" {
		t.Errorf("this cutover's source was seen started: %q", got)
	}
}

// D1 and D3, the lab, release 146: a source that was off (listed off for
// 9 minutes), to be left as it is, its cutover held by a before-start
// hook. The record said "the new VM is started ... both are now on the
// network" before the hook held the new VM; the hold and the give-up said
// only "Nothing was done to the source".
func TestASourceLeftOffIsSaidOff(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s", Name: "s", Kind: "agent", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "vmware"}, Power: "off", PowerAt: time.Now()}
	m.Nodes[src.ID] = src
	m.Dests["h"] = &Destination{Name: "h", Driver: "hci"}
	j := &Job{ID: "j", Name: "j", SourceNode: src.ID, Destination: "h", SourceAfter: "keep", StartDest: true, State: "cutover"}
	m.Jobs["j"] = j
	m.sourceOff(j, src)
	l := strings.Join(j.Log, "\n")
	if strings.Contains(l, "both") || strings.Contains(l, "the new VM is started.") || !strings.Contains(l, "it was off before the cutover and stays off") || !strings.Contains(l, "started as the last step") {
		t.Errorf("the line before the start:\n%s", l)
	}
	if s := m.heldSrcState(j); !strings.Contains(s, "off before the cutover and stays off") {
		t.Errorf("the hold: %q", s)
	}
	if s := m.heldSourceBack(j, "Nothing was done to the source"); s != "Nothing was done to the source: it was off before the cutover and stays off" {
		t.Errorf("the give-up: %q", s)
	}
	// A source that runs: as before, and the start is not said as done.
	src.Power = "on"
	j.Log = nil
	m.sourceOff(j, src)
	if l := strings.Join(j.Log, "\n"); !strings.Contains(l, "both will be on the network") {
		t.Errorf("a source that runs:\n%s", l)
	}
	if s := m.heldSrcState(j); s != "nothing was done to the source: it stays as it is while the cutover waits" {
		t.Errorf("the hold of a source that runs: %q", s)
	}
}
