package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// recorderVM is a VM with a disk for its system, one for recordings and one for data, and
// its new VM.
func recorderVM(t *testing.T, empty ...string) (*Manager, *Job, *Node, *Node) {
	t.Helper()
	m, _ := testManager(t)
	src := vmWithDisks(t, m, "Hard disk 1", "Hard disk 2", "Hard disk 3")
	src.Knows = append(src.Knows, KnowsEmptyDisks)
	j, err := m.CreateJob(&Job{SourceNode: src.ID, EmptyDisks: empty})
	if err != nil {
		t.Fatal(err)
	}
	rcv, err := m.register(&RegisterReq{Kind: "receiver", Name: "new", MACs: []string{"52:54:00:00:00:01"}, DiskMB: []int64{1 << 10, 2 << 10, 3 << 10}, Knows: []string{KnowsEmptyDisks}}, "192.0.2.9")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.State, j.VM = "provisioned", nil
	m.bind(j, rcv)
	m.mu.Unlock()
	return m, j, src, rcv
}

// copyIsGood: the reader has read these disks to the end, and says so.
func copyIsGood(m *Manager, j *Job) {
	all := vmDisks()
	copied, news := inventory.PartEmpty(all, j.EmptyDisks)
	res := &transfer.SendResult{Sent: transfer.DiskRefs(copied), Empty: news}
	j.Passes[len(j.Passes)-1].Start = time.Now().Add(-100 * time.Second)
	for i, d := range copied {
		res.Targets = append(res.Targets, transfer.TargetInfo{Disk: i, Size: d.Size})
		res.Disks = append(res.Disks, transfer.DiskStats{Size: d.Size, Blocks: d.Size >> 22, SentBlocks: d.Size >> 22, SentBytes: d.Size})
	}
	m.passDone(j, res, "")
}

func vmDisks() (l []inventory.Disk) {
	for i := 0; i < 3; i++ {
		l = append(l, inventory.Disk{Index: i, Name: fmt.Sprintf("Hard disk %d", i+1), Size: int64(i+1) << 30})
	}
	return l
}

// The choice at set-up: the disk is on the new VM, and no copy reads it.
func TestADiskIsChosenNewAndEmpty(t *testing.T) {
	m, j, src, rcv := recorderVM(t, "hard disk 2")
	if strings.Join(j.Disks, ",") != "Hard disk 1,Hard disk 2,Hard disk 3" || len(j.DisksLeft) > 0 || j.Spec == nil || len(j.Spec.DiskMB) != 3 {
		t.Errorf("the disks of the new VM: %q, left %v, %+v", j.Disks, j.DisksLeft, j.Spec)
	}
	if l := logOf(j); !strings.Contains(l, "as chosen, the new VM gets Hard disk 2 (2.0 GiB) new and empty: what is on it now is not copied") {
		t.Errorf("the record:\n%s", l)
	}
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	if c := lastCmd(m, src); strings.Join(c.Disks, ",") != "Hard disk 1,Hard disk 3" || strings.Join(c.EmptyDisks, ",") != "Hard disk 2" {
		t.Errorf("the order: copy %q, new %q", c.Disks, c.EmptyDisks)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	copyIsGood(m, j)
	if len(j.EmptyAs) != 1 || len(j.UnusedDisks) > 0 || strings.Contains(logOf(j), "no copy writes") {
		t.Errorf("after a copy: %+v, unused %v", j.EmptyAs, j.UnusedDisks)
	}
	if mc := m.copiedMachine(j); mc == nil || (len(mc.Disks) != 2 || len(mc.EmptyDisks) != 1) {
		t.Errorf("a start from the last copy: %+v", mc)
	}
	// Two programs have to know such disks. One that does not would write the next disk
	// into the place of this one.
	j.State, rcv.Knows = "synced", nil
	if err := m.startPass(j, false); err == nil || !strings.Contains(err.Error(), "Start the new VM from the boot image again") {
		t.Errorf("a boot image of before: %v", err)
	}
	rcv.Knows, src.Knows = []string{KnowsEmptyDisks}, nil
	if err := m.startPass(j, false); err == nil || !strings.Contains(err.Error(), "Update it, or choose to copy") {
		t.Errorf("a reader of before: %v", err)
	}
}

func TestADiskThatCannotBeChosenNewAndEmpty(t *testing.T) {
	m, _ := testManager(t)
	n := vmWithDisks(t, m, "Hard disk 1", "Hard disk 2", "Hard disk 3")
	m.mu.Lock()
	n.Machine.Disks[2].NotEmpty = &inventory.Need{Why: inventory.NeedData, On: "E:", Who: "SQL Server MAIN"}
	m.mu.Unlock()
	for _, c := range []struct {
		knows bool
		disks []string
		empty string
		want  string
	}{
		{true, nil, "Hard disk 1", "disk Hard disk 1 cannot be new and empty on the new VM: the machine starts from it. Choose to copy it"},
		{true, nil, "Hard disk 3", "disk Hard disk 3 cannot be new and empty on the new VM: data of a database lies on it: SQL Server MAIN (E:). Choose to copy it"},
		{true, nil, "Hard disk 9", `asked for "Hard disk 9"`},
		{false, nil, "Hard disk 2", "the program that reads this machine is too old for that"},
		{true, []string{"Hard disk 1"}, "Hard disk 2", ""},
	} {
		m.mu.Lock()
		if n.Knows = nil; c.knows {
			n.Knows = []string{KnowsEmptyDisks}
		}
		m.mu.Unlock()
		j, err := m.CreateJob(&Job{SourceNode: n.ID, Disks: c.disks, EmptyDisks: []string{c.empty}})
		if c.want != "" {
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s: %v", c.empty, err)
			}
			continue
		}
		if err != nil || strings.Join(j.Disks, ",") != "Hard disk 1,Hard disk 2" || len(j.DisksLeft) != 1 || j.DisksLeft[0].Name != "Hard disk 3" {
			t.Errorf("one new, one left: %v, %+v", err, j)
		}
	}
}

// Until the cutover the choice can be another one. A disk that was new and is copied now
// has no copy yet: the cutover brings it over before its final copy.
func TestTheChoiceOfNewDisksChanges(t *testing.T) {
	m, j, src, _ := recorderVM(t)
	set := func(l string) error { return m.Action(j.ID, "settings", `{"empty_disks":`+l+`}`) }
	pass := func() {
		t.Helper()
		if err := m.Action(j.ID, "sync", ""); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		copyIsGood(m, j)
		m.mu.Unlock()
	}
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	if err := set(`["Hard disk 2"]`); err == nil || !strings.Contains(err.Error(), "a copy of this machine is running") {
		t.Errorf("while a copy runs: %v", err)
	}
	m.mu.Lock()
	copyIsGood(m, j)
	at := time.Now()
	j.LookedAt = &at
	src.Machine.Disks[1].Shares = []string{"Backup"}
	m.mu.Unlock()
	if len(j.SrcDisks) != 3 {
		t.Fatalf("the disks of the first copy: %+v", j.SrcDisks)
	}
	if err := set(`["Hard disk 1"]`); err == nil || !strings.Contains(err.Error(), "the machine starts from it") {
		t.Errorf("the first disk: %v", err)
	}
	if err := set(`["Hard disk 2"]`); err != nil {
		t.Fatal(err)
	}
	if l := logOf(j); !strings.Contains(l, "the new VM gets Hard disk 2 (2.0 GiB) new and empty: what is on it now is not copied any more. Its folders have to be made again by the program that uses it, and after the cutover by hand those that others reach over the network: Backup") {
		t.Errorf("the record:\n%s", l)
	}
	if len(j.SrcDisks) != 2 || j.SrcDisks[1].Name != "Hard disk 3" || len(j.Disks) != 3 || j.LookedAt != nil {
		t.Errorf("copied from now on: %+v of %q (looked at: %v)", j.SrcDisks, j.Disks, j.LookedAt)
	}
	pass()
	if c := lastCmd(m, src); strings.Join(c.Disks, ",") != "Hard disk 1,Hard disk 3" || j.State != "synced" {
		t.Errorf("the next copy: %q, %s %s", c.Disks, j.State, j.Detail)
	}
	if err := set(`[]`); err != nil {
		t.Fatal(err)
	}
	if len(j.SrcDisks) != 3 || j.SrcDisks[1].Name != "Hard disk 2" || strings.Join(j.DisksToCome, "") != "Hard disk 2" || len(j.EmptyDisks) > 0 {
		t.Errorf("copied again: %+v, to come %q", j.SrcDisks, j.DisksToCome)
	}
	m.mu.Lock()
	n := m.nextRound(j, time.Now(), time.Time{}, time.Now())
	m.mu.Unlock()
	if n.what != "catch-up" || !n.disks || n.takes < 20*time.Second || n.takes > time.Minute { // 2 of the 6 GiB that took 100 s
		t.Errorf("before the final copy: %+v", n)
	}
	pass()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(j.DisksToCome) > 0 || comesFirst(j) {
		t.Errorf("it has its copy: %q", j.DisksToCome)
	}
}

// Of a VM that is read from outside it shows only in the copied system's settings that a
// disk is needed. No cutover begins then, and the way on is to copy the disk.
func TestANeededDiskHoldsTheCutover(t *testing.T) {
	need := inventory.DiskNeed{Disk: "Hard disk 2", Need: inventory.Need{Why: inventory.NeedPaging, On: "/srv/rec", Dev: "UUID=1"}}
	for _, from := range []string{"look", "reader", "adaptation"} {
		m, j, src, _ := recorderVM(t, "Hard disk 2")
		if err := m.Action(j.ID, "sync", ""); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		copyIsGood(m, j)
		b, _ := json.Marshal([]inventory.DiskNeed{need})
		switch from {
		case "look":
			m.emptyFound(j, []inventory.DiskNeed{need})
			m.emptyFound(j, []inventory.DiskNeed{need, {Disk: "Hard disk 3"}})
		case "reader":
			m.mu.Unlock()
			if err := m.Action(j.ID, "sync", ""); err != nil {
				t.Fatal(err)
			}
			if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Error: "disk Hard disk 2 cannot be new", NotEmpty: &need}); err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			j.State = "synced"
		case "adaptation":
			j.SourceAfter = "shutdown"
			p := &Pass{Final: true, Finalize: "[finalize] RESULT starts=yes\n[finalize] RESULT needed=" + string(b) + "\n"}
			if !m.adaptCheck(j, p) {
				t.Errorf("the cutover is not held")
			}
		}
		const why = "disk Hard disk 2 cannot be new and empty on the new VM: the page file or swap file of the system lies on it (/srv/rec). Choose to copy it"
		if n := strings.Count(logOf(j), "WARNING: "+why); n != 1 {
			t.Errorf("%s: said %d times:\n%s", from, n, logOf(j))
		}
		v := m.cutoverCheckOf(j).EmptyHold
		m.mu.Unlock()
		if v == nil || v.Why != why || len(v.Disks) != 1 || v.Size != 2<<30 || from != "reader" && (v.Seconds < 40 || v.Seconds > 60) { // 4 GiB took 100 s
			t.Fatalf("%s: before a cutover: %+v", from, v)
		}
		if from == "adaptation" {
			m.mu.Lock()
			j.State = "failed"
			m.mu.Unlock()
		} else if err := m.Action(j.ID, "cutover", ""); err == nil || err.Error() != why {
			t.Errorf("%s: a cutover: %v", from, err)
		}
		if err := m.Action(j.ID, "settings", `{"empty_disks":[]}`); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if m.cutoverHold(j) != "" || m.cutoverCheckOf(j).EmptyHold != nil {
			t.Errorf("%s: it is copied now: %q", from, m.cutoverHold(j))
		}
		m.mu.Unlock()
		// The cutover brings it over first, while the source still works: with every other
		// disk where the last copy left no record of what is written since.
		first := "hcimig compares the whole disk first (about 3 min)"
		if from != "look" {
			first = "no copy has Hard disk 2 yet: it is copied first"
			m.mu.Lock()
			j.NoRecord = 0
			m.mu.Unlock()
			if err := m.Action(j.ID, "change-record", "trusted"); err != nil {
				t.Fatal(err)
			}
		}
		if err := m.Action(j.ID, "cutover", ""); err != nil {
			t.Fatalf("%s: %v", from, err)
		}
		m.mu.Lock()
		if j.State != "syncing" || !j.ThenCutover || !strings.Contains(logOf(j), first) {
			t.Errorf("%s: the cutover after that: %s\n%s", from, j.State, logOf(j))
		}
		m.mu.Unlock()
	}
}

// The record, the list for others and the report say it as it was at the cutover.
func TestNewDisksInTheRecord(t *testing.T) {
	m, j, src, _ := recorderVM(t, "Hard disk 2")
	m.mu.Lock()
	defer m.mu.Unlock()
	src.Machine.Disks[1].Shares = []string{"Backup"}
	m.freezeDisks(j, src)
	if c := j.DisksCut; len(c.Copied) != 2 || len(c.Empty) != 1 || len(c.Left) != 0 {
		t.Fatalf("at the cutover: %+v", c)
	}
	src.Machine.Disks = src.Machine.Disks[:1]
	j.State = "done"
	j.Passes = append(j.Passes, Pass{Final: true, OK: true})
	h := m.handoffOf(j)
	if len(h.Disks) != 3 || !h.Disks[1].Empty || len(h.LeftOut) != 0 {
		t.Fatalf("the hand-off record: %+v, left %+v", h.Disks, h.LeftOut)
	}
	b, _ := json.Marshal(h)
	if !strings.Contains(string(b), `{"name":"Hard disk 2","bytes":2147483648,"bus":"ide","new_empty":true,"shares":["Backup"]}`) {
		t.Errorf("for others: %s", b)
	}
	if row := strings.Join(handoffCells(h), "|"); !strings.Contains(row, "Hard disk 2 2147483648 ide new-empty") {
		t.Errorf("the table: %s", row)
	}
	r := m.reportOf(j)
	if got, want := diskRowsOf(r), "Hard disk 1, 1.0 GiB: Yes; Hard disk 2, 2.0 GiB: New and empty on the new VM, as chosen; Hard disk 3, 3.0 GiB: Yes"; got != want {
		t.Errorf("the report: %s", got)
	}
	// A folder that others reach is open until somebody made it again. A disk with none
	// leaves nothing to do.
	w := reportWords["en"]
	open := func() (l []string) {
		for _, x := range r.follow(w) {
			if x.Key == "newdisk" {
				title, sub := x.title(w)
				if l = append(l, x.T); strings.Contains(title+sub, "Backup") || strings.Contains(title+sub, "Hard disk") {
					t.Errorf("in a list of machines: %q, %q", title, sub)
				}
			}
		}
		return l
	}
	if l := open(); len(l) != 1 || !strings.Contains(l[0], "new and empty on the new VM: Backup (Hard disk 2, 2.0 GiB). Make these folders there again") {
		t.Errorf("open: %q", l)
	}
	r.Handoff.Disks[1].Shares = nil
	if l := open(); len(l) > 0 {
		t.Errorf("without a shared folder: %q", l)
	}
}

// A disk that is nearly full and written over again and again is named, for a person to
// choose. One that the system needs, one with room and one that is only read are not.
func TestADiskThatIsWrittenOverAndOver(t *testing.T) {
	m, j, src, _ := recorderVM(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	full := func(at string, used int64) []inventory.DiskVolume {
		return []inventory.DiskVolume{{At: at, Size: 100 << 20, Used: used << 20}}
	}
	d := src.Machine.Disks
	d[0].Holds, d[1].Holds, d[2].Holds = full("/", 99), full("/srv/rec", 95), full("/srv/pg", 97)
	d[2].NotEmpty = &inventory.Need{Why: inventory.NeedData}
	now := time.Now()
	good := func(at time.Duration, mb ...int64) {
		t.Helper()
		res := &transfer.SendResult{Sent: transfer.DiskRefs(vmDisks()[:len(mb)])}
		for i, n := range mb {
			res.Disks = append(res.Disks, transfer.DiskStats{Disk: i, Size: d[i].Size, SentBytes: n << 20})
		}
		j.Passes = append(j.Passes, Pass{Start: now.Add(at), OK: true})
		m.noteWrittenOver(j, &j.Passes[len(j.Passes)-1], res)
	}
	good(0, 1<<10, 2<<10, 3<<10)
	if len(j.WrittenOver) > 0 {
		t.Errorf("after the first copy, which brings everything: %+v", j.WrittenOver)
	}
	good(12*time.Hour, 200, 60, 300)
	good(13*time.Hour, 0, 9, 0)
	good(13*time.Hour+time.Minute, 0, 0, 0) // says nothing: a minute later
	if l := j.WrittenOver; len(l) != 1 || l[0] != (WrittenOver{"Hard disk 2", 216 << 20, 2}) {
		t.Fatalf("written over: %+v", l)
	}
	d[1].Holds = full("/srv/rec", 50)
	good(26*time.Hour, 0, 100, 0)
	if len(j.WrittenOver) > 0 {
		t.Errorf("half of it is free: %+v", j.WrittenOver)
	}
	d[1].Holds = full("/srv/rec", 95)
	good(38*time.Hour, 0, 100, 0)
	good(50*time.Hour, 0, 3, 0)
	if len(j.WrittenOver) > 0 {
		t.Errorf("hardly written to: %+v", j.WrittenOver)
	}
}
