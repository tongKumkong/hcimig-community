package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// Follow-ups of the lab round of 2026-12-11 (batch D), one test each.

// F2: a Windows agent installed again reports the same identity (its
// hardware UUID and MachineGuid, or MachineGuid alone): the same source.
func TestSameWindowsMachineAgain(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	defer m.mu.Unlock()
	id := inventory.WindowsMachineID("03000200-0400-0500-0006-000700080009", "6F1E8B2A-1B2C-4D3E-9F40-112233445566")
	if id != "guid=6f1e8b2a-1b2c-4d3e-9f40-112233445566" {
		t.Fatalf("placeholder UUID: %q", id)
	}
	old := &Node{ID: "oldw", Name: "sql1", Kind: "agent", LastSeen: time.Now().Add(-time.Hour), JobID: "jwin",
		Machine: &inventory.Machine{Platform: "windows", MachineID: id}}
	m.Nodes["oldw"] = old
	m.Jobs["jwin"] = &Job{ID: "jwin", Name: "sql1", State: "failed", SourceNode: "oldw"}
	r := &RegisterReq{Kind: "agent", Name: "sql1", Machine: &inventory.Machine{Platform: "windows", MachineID: id}}
	if n := m.sameMachineAgain(r, &enrolScope{how: "code"}); n != old {
		t.Fatalf("same Windows identity: %v", n)
	}
	if !strings.Contains(strings.Join(m.Jobs["jwin"].Log, "\n"), "the id Windows gave itself at setup") {
		t.Errorf("the record must say what the identity rests on:\n%s", strings.Join(m.Jobs["jwin"].Log, "\n"))
	}
	r.Machine.MachineID = "guid=00000000-1111-2222-3333-444444444444"
	if n := m.sameMachineAgain(r, &enrolScope{how: "code"}); n != nil {
		t.Fatal("another MachineGuid is another machine")
	}
}

// F1: a volume read without a shadow copy is in the record; the last
// regular copy doing so holds a cutover until a person accepts it; a final
// copy doing so is a "needs a look" in the check after the cutover; an
// agent that sends no such list changes nothing.
func TestVolumesReadLive(t *testing.T) {
	m, j, src := winRig(t)
	copyWith := func(final bool, n *ShadowNote) {
		t.Helper()
		m.mu.Lock()
		j.State = "synced"
		if err := m.startPass(j, final); err != nil {
			m.mu.Unlock()
			t.Fatal(err)
		}
		m.mu.Unlock()
		if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Shadow: n}); err != nil {
			t.Fatal(err)
		}
	}
	live := &ShadowNote{Mode: "set", Volumes: []string{"C:"}, Live: []string{"D: (no shadow copy: Win32_ShadowCopy.Create returned 0x8004231f)"}}
	copyWith(false, live)
	m.mu.Lock()
	if j.ShadowLive == nil || len(j.ShadowLive.Volumes) != 1 || !loggedIn(j, "A cutover is refused while the last copy reads a volume this way") {
		m.mu.Unlock()
		t.Fatalf("not held: %+v %v", j.ShadowLive, j.Log)
	}
	why := m.cutoverHold(j)
	if !strings.Contains(why, "D: (no shadow copy") || !strings.Contains(why, "accept-live yes") || !strings.Contains(why, "boot image") {
		t.Errorf("why: %s", why)
	}
	if w := shadowWords(j.Shadow); !strings.Contains(w, "read while Windows was running, without a shadow copy: D:") || !shadowWeak(j.Shadow) {
		t.Errorf("words: %s", w)
	}
	cc := m.cutoverCheckOf(j)
	if cc.LiveHold == nil || !cc.LiveHold.Holds || cc.LiveHold.Accepted {
		t.Errorf("cutover-check: %+v", cc.LiveHold)
	}
	m.mu.Unlock()
	if err := m.Action(j.ID, "cutover", ""); err == nil || !strings.Contains(err.Error(), "without a shadow copy") {
		t.Fatalf("cutover not refused: %v", err)
	}
	if err := m.Action(j.ID, "cutover-at", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); err == nil || !strings.Contains(err.Error(), "without a shadow copy") {
		t.Fatalf("planned cutover not refused: %v", err)
	}
	if err := m.Action(j.ID, "accept-live", "maybe"); err == nil {
		t.Fatal("a word it does not know")
	}
	if err := m.Action(j.ID, "accept-live", "yes"); err != nil {
		t.Fatal(err)
	}
	m.noteCutoverBy(j.ID, "accept-live", "yes", "alice")
	m.mu.Lock()
	if m.cutoverHold(j) != "" || j.ShadowLive.AcceptedAt == nil || j.ShadowLive.AcceptedBy != "alice" {
		t.Errorf("accepted: %+v", j.ShadowLive)
	}
	if cc := m.cutoverCheckOf(j); cc.LiveHold == nil || cc.LiveHold.Holds || cc.LiveHold.AcceptedBy != "alice" {
		t.Errorf("cutover-check after the word: %+v", cc.LiveHold)
	}
	m.mu.Unlock()
	// The same volume live again: the word stands; another one: asked again.
	copyWith(false, live)
	m.mu.Lock()
	if j.ShadowLive.AcceptedAt == nil {
		t.Error("the word for the same volumes is lost")
	}
	m.mu.Unlock()
	copyWith(false, &ShadowNote{Mode: "set", Volumes: []string{"C:"}, Live: []string{"E: (its shadow copy cannot be opened: access denied)"}})
	m.mu.Lock()
	if j.ShadowLive.AcceptedAt != nil || m.cutoverHold(j) == "" {
		t.Error("other volumes need a word of their own")
	}
	m.mu.Unlock()
	// A copy with every volume from a shadow copy ends the hold.
	copyWith(false, &ShadowNote{Mode: "writers", Volumes: []string{"C:", "D:", "E:"}})
	m.mu.Lock()
	if j.ShadowLive != nil || m.cutoverHold(j) != "" || !loggedIn(j, "a cutover is no longer held") {
		t.Errorf("not freed: %+v", j.ShadowLive)
	}
	m.mu.Unlock()
	// Only the final copy reads one live: the warning names it, the check
	// after the cutover asks for a look, the report says it.
	copyWith(true, &ShadowNote{Mode: "writers", Volumes: []string{"C:"}, Writers: []string{"Registry Writer"}, Live: []string{"F: (no shadow copy: no room)"}})
	m.mu.Lock()
	defer m.mu.Unlock()
	if !loggedIn(j, "the FINAL copy of this Windows machine read while Windows was running, without a shadow copy: F: (no shadow copy: no room)") {
		t.Fatalf("final warning: %v", j.Log)
	}
	if j.ShadowLive != nil {
		t.Error("a final copy does not hold a cutover that is on its way")
	}
	j.State = "done"
	m.checkBegin(j, nil, true)
	if r := j.Check.row(rowLive); r == nil || r.State != rowLook || j.Check.State != checkLook || !strings.Contains(j.Check.Why, "F:") {
		t.Fatalf("check: %+v", j.Check)
	}
	rm := m.reportOf(j)
	gs := reportCtx{w: reportWords["en"], z: time.UTC}.checks(rm)
	n := 0
	for _, g := range gs {
		for _, row := range g.Rows {
			if row.Key == "live" || row.Key == rowLive {
				n++
				if row.K != rsBad || !strings.Contains(row.Ev, "F: (no shadow copy: no room)") {
					t.Errorf("report row: %+v", row)
				}
			}
		}
	}
	if n != 1 || resultOf(rm, gs) != resLook {
		t.Errorf("report: %d rows, result %s", n, resultOf(rm, gs))
	}
}

// F1: an agent older than the list says nothing of it: nothing changes.
func TestOldAgentNoLiveList(t *testing.T) {
	m, j, src := winRig(t)
	m.mu.Lock()
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	m.mu.Unlock()
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Shadow: &ShadowNote{Mode: "volumes", Volumes: []string{"C:", "D:"}}}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.ShadowLive != nil || m.cutoverHold(j) != "" || m.liveHoldOf(j) != nil {
		t.Fatalf("held without a word of it: %+v", j.ShadowLive)
	}
}

// F3: a source read through its platform is named by its copied disks once
// they were looked at; the platform's words are kept beside it, and a later
// inventory from the reader does not bring the old name back.
func TestSystemNamedByItsCopiedDisks(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "app-22", &Origin{Site: "local", Connection: "vc"})
	n.Machine.OS, n.Secret = "Microsoft Windows Server 2016 or later (64-bit)", "reader-secret"
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), JobID: j.ID}
	m.Nodes["r"] = rcv
	j.Receiver = "r"
	at := time.Now().UTC().Add(-time.Minute)
	raw, _ := json.Marshal(&transfer.Status{Phase: "idle", Guest: &inventory.GuestLook{Platform: "windows", OS: "Windows Server 2022 Datacenter"}, GuestAt: &at})
	rcv.Status = raw
	m.lookStatus(rcv)
	if n.Machine.OS != "Windows Server 2022 Datacenter" || n.Machine.PlatformOS != "Microsoft Windows Server 2016 or later (64-bit)" {
		m.mu.Unlock()
		t.Fatalf("named: %q (platform %q)", n.Machine.OS, n.Machine.PlatformOS)
	}
	if !loggedIn(j, `the copied disks say the system is "Windows Server 2022 Datacenter"; the source platform calls it "Microsoft Windows Server 2016 or later (64-bit)"`) {
		t.Errorf("record: %v", j.Log)
	}
	if r := m.reportOf(j); r.OS != "Windows Server 2022 Datacenter" {
		t.Errorf("report: %q", r.OS)
	}
	secret := n.Secret
	m.mu.Unlock()
	// The reader looks at its VM again: the platform's words, a disk more.
	fresh := *n.Machine
	fresh.OS, fresh.PlatformOS = "Microsoft Windows Server 2016 or later (64-bit)", ""
	fresh.Disks = append(append([]inventory.Disk(nil), fresh.Disks...), inventory.Disk{Name: "sdb", Size: 1 << 30})
	m.noteMachine("src", secret, &fresh)
	m.mu.Lock()
	defer m.mu.Unlock()
	if n.Machine.OS != "Windows Server 2022 Datacenter" || len(n.Machine.Disks) != 2 {
		t.Fatalf("after the reader's look: %q, %d disks", n.Machine.OS, len(n.Machine.Disks))
	}
	// An agent in its machine says its own name: never replaced.
	a := &Node{Machine: &inventory.Machine{Platform: "windows", OS: "Windows Server 2019 Standard"}, SeenOS: "Windows Server 2022"}
	if seenOS(a, a.Machine) != a.Machine {
		t.Error("an agent's own word is replaced")
	}
}

// F4: before a job is made for a source read through its platform, its
// reader is asked to look now; the job is made from the answer. Without an
// answer in time (or from an older reader) the record says when the disks
// were last seen.
func TestFreshLookBeforeAJob(t *testing.T) {
	m, _ := testManager(t)
	defer func(w time.Duration) { freshLookWait = w }(freshLookWait)
	freshLookWait = 300 * time.Millisecond
	m.mu.Lock()
	n := mapNode(m, "src", "app-1", &Origin{Site: "local", Connection: "vc"})
	n.Secret, n.Knows, n.InvAt = "s", []string{KnowsInventoryNow}, time.Now().Add(-4*time.Minute)
	m.mu.Unlock()
	// The reader answers with a disk more.
	go func() {
		for i := 0; i < 100; i++ {
			m.mu.Lock()
			asked := len(ordersOf(n, CmdInventoryNow)) > 0
			mc := *n.Machine
			m.mu.Unlock()
			if asked {
				mc.Disks = append(append([]inventory.Disk(nil), mc.Disks...), inventory.Disk{Name: "sdb", Size: 2 << 30})
				m.noteMachine("src", "s", &mc)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if line := m.freshLook("src"); line != "" {
		t.Fatalf("answered, yet: %s", line)
	}
	m.mu.Lock()
	if len(n.Machine.Disks) != 2 || time.Since(n.InvAt) > time.Minute {
		t.Errorf("the answer is not what the job is made from: %+v", n.Machine.Disks)
	}
	// Just seen: not asked again.
	n.queue = nil
	m.mu.Unlock()
	if line := m.freshLook("src"); line != "" || len(ordersOf(n, CmdInventoryNow)) != 0 {
		t.Errorf("a fresh inventory was asked for again: %q", line)
	}
	// Silent: the line, with the time last seen.
	m.mu.Lock()
	n.InvAt = time.Now().Add(-time.Hour)
	seenAt := n.InvAt.UTC().Format("2006-01-02 15:04:05 MST")
	m.mu.Unlock()
	t0 := time.Now()
	line := m.freshLook("src")
	if !strings.Contains(line, "as its reader last saw them, at "+seenAt) || !strings.Contains(line, "did not answer a fresh look within") || time.Since(t0) < freshLookWait {
		t.Errorf("silent reader: %q after %s", line, time.Since(t0))
	}
	m.mu.Lock()
	if len(m.invWait["src"]) != 0 {
		t.Error("a waiter is left behind")
	}
	// An older reader is not waited for.
	n.Knows = nil
	m.mu.Unlock()
	t0 = time.Now()
	if line := m.freshLook("src"); !strings.Contains(line, "older than this order") || time.Since(t0) > 100*time.Millisecond {
		t.Errorf("older reader: %q", line)
	}
	// An agent inside its machine is not asked.
	m.mu.Lock()
	n.VMRef = ""
	m.mu.Unlock()
	if line := m.freshLook("src"); line != "" {
		t.Errorf("an agent: %q", line)
	}
}

// F5: the console and the command line (the check's state and its line)
// and the migration report give one verdict, on a table of cases.
func TestOneVerdict(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	cases := []struct {
		id, log string
		mod     func(j *Job)
		up      bool
		want    string
	}{
		{"clean", "", nil, true, resChecked},
		{"warned", "[finalize] WARN: the network settings of eth1 could not be carried over", nil, true, resLook},
		{"hidden-disk", "", nil, true, resLook},
		{"not-adapted", "", nil, true, resLook},
		{"pending", "", nil, false, resPending},
		{"pending-warned", "[finalize] WARN: no VirtIO driver", nil, false, resLook},
		{"zeros", "", func(j *Job) { j.Unreadable = &UnreadableNote{Bytes: 8192, Accepted: true} }, true, resLook},
		{"started-anyway", "", func(j *Job) { j.StartedAnyway = "start:192.0.2.9 answered" }, true, resLook},
	}
	verdicts := func(id string) (console, line, report string) {
		t.Helper()
		m.verdictNow(id)
		m.mu.Lock()
		j := m.Jobs[id]
		console = map[string]string{checkOK: resChecked, checkLook: resLook, checkPending: resPending}[j.Check.State]
		line = checkWords(j.Check)
		rm := m.reportOf(j)
		m.mu.Unlock()
		m.reportTrails([]*reportMachine{rm})
		return console, line, reportResult(rm)
	}
	for _, c := range cases {
		m.mu.Lock()
		r.source("src-"+c.id, "", true, "Ubuntu 22.04")
		j := r.cut(t, c.id, c.log, c.mod)
		// What the switch to the new VM's disk finds (set by the cutover).
		switch c.id {
		case "hidden-disk":
			j.IDEHidden, j.Spec.DiskMB = 1, []int64{1000, 1000}
		case "not-adapted":
			j.NotAdapted = "unknown"
		}
		if c.up {
			m.checkUp(j, "the platform says the guest tools run")
		}
		m.mu.Unlock()
		console, line, report := verdicts(c.id)
		if console != c.want || report != c.want {
			t.Errorf("%s: console %s, report %s, want %s (rows %+v)", c.id, console, report, c.want, j.Check.Rows)
		}
		if (c.want == resLook) != strings.HasPrefix(line, "Migrated, needs a look: ") || (c.want == resChecked) != (line == "Migrated, checked") {
			t.Errorf("%s: the command line says %q", c.id, line)
		}
		m.mu.Lock()
		if c.want == resLook && j.Check.row(rowReport) != nil && j.Check.Why == "" {
			t.Errorf("%s: no reason", c.id)
		}
		if c.id == "warned" && !strings.Contains(j.Check.Why, "eth1") {
			t.Errorf("the reason names what was found: %q", j.Check.Why)
		}
		if c.id == "started-anyway" && j.Check.row(rowReport) != nil {
			t.Error("a check that says it itself gets no second row")
		}
		m.mu.Unlock()
		// Asked again: nothing changes, nothing is counted twice.
		if c2, _, r2 := verdicts(c.id); c2 != console || r2 != report {
			t.Errorf("%s: a second time %s/%s", c.id, c2, r2)
		}
	}
	// What needed a look is put right: the verdict follows.
	m.mu.Lock()
	j := m.Jobs["hidden-disk"]
	j.IDEHidden = 0
	m.mu.Unlock()
	if console, line, report := verdicts("hidden-disk"); console != resChecked || report != resChecked || line != "Migrated, checked" {
		t.Errorf("put right: %s %s %q", console, report, line)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.Check.row(rowReport) != nil {
		t.Error("the row stays")
	}
}
