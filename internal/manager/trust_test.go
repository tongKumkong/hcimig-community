package manager

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/transfer"
)

// The one rule for a source's record of what changed (trust.go): a record
// not proven on real systems (Hyper-V RCT here) is "checked" by default:
// copies use it plus a random sample, and a cutover begins with a
// compare-everything copy while the source keeps running, whose result
// gates the final copy. "off" uses no record, "trusted" no sample and no
// compare. A record caught wrong (by the sample or by the compare) is
// distrusted for good, said loudly and counted per kind.
func TestChangeRecordTrust(t *testing.T) {
	unprovenRecord(t, "hyperv")
	m, _ := collectorManager(t, t.TempDir())
	const gb = int64(1) << 30
	m.mu.Lock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Secret: "a", wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Platform: "hyperv", Host: "hv-a", Disks: []inventory.Disk{{Size: 100 * gb}}, Tracking: &inventory.Tracking{Short: true, How: "Hyper-V resilient change tracking", Why: "rct"}}}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	m.mu.Unlock()
	tracked := &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}, Sizes: []int64{100 * gb}, Changes: []string{"rct/7"}}
	var j *Job
	fresh := func(params map[string]string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		j = &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "synced", Destination: "manual", Path: "auto", Token: "t",
			Spec: &dest.VMSpec{Name: "j1"}, Memo: tracked, PassNo: 2, Params: params,
			Passes: []Pass{
				{OK: true, Start: time.Now().Add(-5 * time.Hour), Seconds: 1200, Compared: 100 * gb},
				{OK: true, Start: time.Now().Add(-30 * time.Minute), Seconds: 60, Compared: 100 * gb, NotRead: 99 * gb},
			}}
		m.Jobs["j1"] = j
		src.queue, rcv.queue = nil, nil
	}
	sent := func() (cmds []*Command) {
		m.mu.Lock()
		defer m.mu.Unlock()
		for i := range src.queue {
			if c := &src.queue[i]; c.Cmd == "sync" {
				cmds = append(cmds, c)
			}
		}
		src.queue = nil
		return
	}
	one := func(what string) *Command {
		t.Helper()
		got := sent()
		if len(got) != 1 {
			t.Fatalf("%s: %d sync commands, want one", what, len(got))
		}
		return got[0]
	}
	done := func(res *transfer.SendResult) {
		m.mu.Lock()
		m.passDone(j, res, "")
		m.mu.Unlock()
	}
	clean := &transfer.SendResult{Memo: tracked, Disks: []transfer.DiskStats{{Disk: 0, Size: 100 * gb, Sampled: 256}}}
	log := func() string { m.mu.Lock(); defer m.mu.Unlock(); return strings.Join(j.Log, "\n") }

	// 1. Checked (the default for an unproven record): a copy uses the
	//    record and samples outside it; the sample scales with the disk.
	fresh(nil)
	if err := m.Action("j1", "sync", ""); err != nil {
		t.Fatal(err)
	}
	c := one("checked copy")
	if c.Last == nil || c.NoRecord || c.Audit || c.Sample < recordSampleMin {
		t.Fatalf("checked copy: last %v, no_record %v, audit %v, sample %d", c.Last != nil, c.NoRecord, c.Audit, c.Sample)
	}
	fresh(nil)
	m.mu.Lock()
	sc := m.shortCutover(src, j)
	f := m.forecastFor(j)
	m.mu.Unlock()
	if sc == nil || f == nil {
		t.Fatalf("short_cutover %v, forecast %v", sc, f)
	}
	if sc.Record != RecordChecked || sc.RecordFrom != "default" || f.Record != RecordChecked || !f.CompareFirst || f.CompareSeconds != 1200 {
		t.Fatalf("checked: short_cutover %+v, forecast %+v", sc, f)
	}
	if !strings.Contains(f.Why, "compares the whole disk first, about 20 min, the machine keeps running") {
		t.Fatalf("the forecast does not say the compare comes first: %q", f.Why)
	}

	// 2. Trusted (in Settings for the kind): no sample, no compare first.
	fresh(nil)
	m.mu.Lock()
	m.setRecordModes(map[string]string{"hyperv": "trusted"})
	m.mu.Unlock()
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	if c := one("trusted cutover"); c.Sample != 0 || c.Audit || c.Last == nil {
		t.Fatalf("trusted: sample %d, audit %v, last %v", c.Sample, c.Audit, c.Last != nil)
	}

	// 3. Off (for the job, over Settings): no record at all.
	fresh(map[string]string{"change_record": "off"})
	if err := m.Action("j1", "sync", ""); err != nil {
		t.Fatal(err)
	}
	if c := one("off"); c.Last != nil || !c.NoRecord || c.Sample != 0 {
		t.Fatalf("off: last %v, no_record %v, sample %d", c.Last != nil, c.NoRecord, c.Sample)
	}
	m.mu.Lock()
	m.setRecordModes(map[string]string{"hyperv": "default"})
	m.mu.Unlock()

	// 4. Cut over, checked: a compare-everything copy first (the source
	//    keeps running), then the final copy by itself.
	fresh(nil)
	m.mu.Lock()
	cc := m.cutoverCheckOf(j)
	m.mu.Unlock()
	if !cc.Can || strings.Join(cc.Steps, ",") != "compare,final" || cc.Record.Mode != RecordChecked || cc.Record.Proven {
		t.Fatalf("cutover check: %+v", cc)
	}
	// The final copy of a cutover failed: it can be ordered again, and the
	// dialog's check says so, as the order itself does.
	m.mu.Lock()
	j.State = "failed"
	cc = m.cutoverCheckOf(j)
	j.State = "new"
	early := m.cutoverCheckOf(j)
	j.State = "failed"
	m.mu.Unlock()
	if !cc.Can || cc.NotNow != "" || early.Can {
		t.Fatalf("cutover check after a failed cutover: %+v; before any copy: %+v", cc, early)
	}
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	if c := one("compare first"); !c.Audit || c.Final || c.Last == nil {
		t.Fatalf("compare first: audit %v, final %v, last %v", c.Audit, c.Final, c.Last != nil)
	}
	if !strings.Contains(log(), "compares the whole disk first") {
		t.Fatalf("the log does not say the compare comes first:\n%s", log())
	}
	done(clean)
	if c := one("after a clean compare"); !c.Final || c.Audit || c.Sample == 0 {
		t.Fatalf("after a clean compare: final %v, audit %v, sample %d", c.Final, c.Audit, c.Sample)
	}
	m.mu.Lock()
	if j.State != "cutover" || j.RecordWrong != nil || j.AuditNext {
		t.Fatalf("after a clean compare: state %s, wrong %v, audit next %v", j.State, j.RecordWrong, j.AuditNext)
	}
	// A fresh compare counts: a cutover now would not repeat it.
	j.State = "synced"
	if need, _ := m.compareFirst(j); need {
		t.Fatal("a compare that just ended is asked for again")
	}
	m.mu.Unlock()

	// The compare finds only blocks of zeros that the record left out: said
	// quietly, the cutover follows, and the record stays in use.
	fresh(nil)
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	one("compare that will find zeros")
	done(&transfer.SendResult{Memo: tracked, Disks: []transfer.DiskStats{{Disk: 0, Size: 100 * gb, Audited: true, UnnamedZeros: 17, RecordAreas: 4}}})
	if c := one("after a compare that found zeros"); !c.Final || c.Audit {
		t.Fatalf("after a compare that found zeros: final %v, audit %v", c.Final, c.Audit)
	}
	if !strings.Contains(log(), "left out 17 block(s) that read as zeros on the source (17 on disk 0)") {
		t.Fatalf("the log does not say what the compare found:\n%s", log())
	}
	m.mu.Lock()
	if p := j.Passes[len(j.Passes)-2]; j.RecordWrong != nil || j.NoMemo || p.UnnamedZeros != 17 || p.RecordMissed != 0 {
		t.Fatalf("after a compare that found zeros: wrong %v, no memo %v, %+v", j.RecordWrong, j.NoMemo, p)
	}
	m.mu.Unlock()

	// 5. The compare catches the record wrong: no cutover, distrusted for
	//    good, loud, counted per kind, in the bundle.
	fresh(nil)
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	one("compare that will fail")
	done(&transfer.SendResult{Memo: tracked, Disks: []transfer.DiskStats{{Disk: 0, Size: 100 * gb, Audited: true, RecordMissed: 3, MissedAt: []int64{1 << 20, 5 << 20, 9 << 20}, RecordAreas: 4}}})
	if got := sent(); len(got) != 0 {
		t.Fatalf("a cutover followed a compare that caught the record wrong: %d commands", len(got))
	}
	m.mu.Lock()
	st, rw, nm := j.State, j.RecordWrong, j.NoMemo
	sc = m.shortCutover(src, j)
	counts := m.recordMisses(nil)
	m.mu.Unlock()
	if st != "synced" || rw == nil || !rw.Audit || rw.Missed != 3 || rw.Kind != "hyperv" || len(rw.Disks) != 1 || len(rw.Disks[0].MissedAt) != 3 || !nm {
		t.Fatalf("caught by the compare: state %s, wrong %+v, no memo %v", st, rw, nm)
	}
	// The compare that found the blocks repaired them: not short any more
	// and why, but nothing that stands as a warning (Missed, the summary).
	if sc.Short || sc.Missed != 0 || !strings.Contains(sc.Why, "missed 3 block(s)") {
		t.Fatalf("short_cutover after the miss: %+v", sc)
	}
	if len(counts) != 0 {
		t.Fatalf("summary counts a miss that is repaired: %+v", counts)
	}
	// While the copy that found them has not ended well, it is counted.
	m.mu.Lock()
	if !rw.Repaired {
		m.mu.Unlock()
		t.Fatal("the compare ended well and the miss is not marked repaired")
	}
	rw.Repaired = false
	open, sc2 := m.recordMisses(nil), m.shortCutover(src, j)
	rw.Repaired = true
	m.mu.Unlock()
	if open["hyperv"].Machines != 1 || open["hyperv"].Blocks != 3 || sc2.Missed != 3 {
		t.Fatalf("not repaired yet: counts %+v, short_cutover %+v", open, sc2)
	}
	if l := log(); !strings.Contains(l, "missed 3 block(s)") || !strings.Contains(l, "short cutovers are off for this machine") || !strings.Contains(l, "the cutover was not started: the copy before it found changes") {
		t.Fatalf("the log does not say it loudly:\n%s", l)
	}
	tmp := t.TempDir()
	if _, err := m.prepareManagerBundle(tmp); err != nil {
		t.Fatal(err)
	}
	rb, _ := os.ReadFile(filepath.Join(tmp, "records.json"))
	if b := string(rb); !strings.Contains(b, `"missed": 3`) || !strings.Contains(b, `"hyperv"`) {
		t.Fatalf("records.json in the bundle:\n%s", b)
	}
	// Every later copy compares everything; the next cutover needs no
	// compare first (it compares everything anyway).
	if err := m.Action("j1", "sync", ""); err != nil {
		t.Fatal(err)
	}
	if c := one("after the miss"); c.Last != nil || !c.NoRecord || c.Sample != 0 {
		t.Fatalf("after the miss: last %v, no_record %v, sample %d", c.Last != nil, c.NoRecord, c.Sample)
	}

	// 6. A sampled block catches it on an ordinary copy: the same.
	fresh(nil)
	if err := m.Action("j1", "sync", ""); err != nil {
		t.Fatal(err)
	}
	one("sampled copy")
	done(&transfer.SendResult{Memo: tracked, ReportWrong: true, Disks: []transfer.DiskStats{{Disk: 0, Size: 100 * gb, Sampled: 300, RecordMissed: 1, MissedAt: []int64{333 << 20}, RecordAreas: -1}}})
	m.mu.Lock()
	if j.RecordWrong == nil || j.RecordWrong.Audit || j.RecordWrong.Missed != 1 || !j.NoMemo || j.RecordWrong.Disks[0].Sampled != 300 {
		t.Fatalf("caught by the sample: wrong %+v, no memo %v", j.RecordWrong, j.NoMemo)
	}
	m.mu.Unlock()
	if !strings.Contains(log(), "found by a sampled block") {
		t.Fatalf("the log does not say the sample found it:\n%s", log())
	}
}

// A planned cutover of a machine with a checked record: the compare is
// started ahead by itself, to end before the planned time; the compares of
// one host are stacked one after the other; a wave's plan says when they
// start and which cannot end in time.
func TestCompareBeforePlannedCutover(t *testing.T) {
	unprovenRecord(t, "hyperv")
	m, _ := collectorManager(t, t.TempDir())
	const gb = int64(1) << 30
	tracked := &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}, Sizes: []int64{10 * gb}, Changes: []string{"rct/7"}}
	now := time.Now()
	m.mu.Lock()
	for _, id := range []string{"a", "b", "c"} {
		m.Nodes["s"+id] = &Node{ID: "s" + id, Kind: "agent", Name: "src-" + id, LastSeen: now, Secret: "a", wake: make(chan struct{}, 1),
			Machine: &inventory.Machine{Platform: "hyperv", Host: "hv-a", Disks: []inventory.Disk{{Size: 10 * gb}}}}
		m.Nodes["r"+id] = &Node{ID: "r" + id, Kind: "receiver", Name: "vm-" + id, LastSeen: now, Secret: "b", JobID: id, IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
		m.Jobs[id] = &Job{ID: id, Name: id, SourceNode: "s" + id, Receiver: "r" + id, State: "synced", Destination: "manual", Path: "auto", Token: "t",
			Spec: &dest.VMSpec{Name: id}, Memo: tracked, PassNo: 2,
			Passes: []Pass{{OK: true, Start: now.Add(-5 * time.Hour), Seconds: 1200, Compared: 10 * gb}}}
	}
	m.Nodes["sc"].Machine.Host = "hv-b" // another host: its own turn
	m.mu.Unlock()
	plan := now.Add(3 * time.Hour)
	for _, id := range []string{"a", "b", "c"} {
		if err := m.Action(id, "cutover-at", plan.Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	}
	pc := m.planCompares([]string{"a", "b", "c"})
	m.mu.Lock()
	starts := m.compareStarts()
	m.mu.Unlock()
	// 20 min each, with half again to spare: 30 min; ends 15 min before. At a round time.
	end := plan.Add(-compareMargin)
	near := func(a, b time.Time) bool { d := b.Sub(a); return d < startsEvery+time.Second && d > -time.Second }
	if !near(starts["b"], end.Add(-30*time.Minute)) || !near(starts["a"], end.Add(-60*time.Minute)) || !near(starts["c"], end.Add(-30*time.Minute)) {
		t.Fatalf("compare starts: a %v b %v c %v (plan %v)", starts["a"], starts["b"], starts["c"], plan)
	}
	if pc.Count != 3 || pc.From == nil || !near(*pc.From, starts["a"]) || len(pc.Late) != 0 || len(pc.Unknown) != 0 {
		t.Fatalf("plan compares: %+v", pc)
	}
	// Not yet time: nothing starts.
	m.mu.Lock()
	m.compareTick()
	busy := m.Jobs["a"].State
	m.mu.Unlock()
	if busy != "synced" {
		t.Fatalf("a compare started %v early", starts["a"].Sub(now))
	}
	// The planned time moves close: the compares start by themselves.
	soon := now.Add(50 * time.Minute)
	for _, id := range []string{"a", "b"} {
		if err := m.Action(id, "cutover-at", soon.Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	}
	pc = m.planCompares([]string{"a", "b"})
	if len(pc.Late) != 1 || pc.Late[0] != "a" {
		t.Fatalf("late compares: %+v", pc)
	}
	m.mu.Lock()
	m.cmpStarts = nil
	m.compareTick()
	ja, jb := m.Jobs["a"], m.Jobs["b"]
	var audit bool
	for _, c := range m.Nodes["sa"].queue {
		audit = audit || c.Cmd == "sync" && c.Audit && !c.Final
	}
	m.mu.Unlock()
	if ja.State != "syncing" || !audit || !ja.AuditNext || jb.State != "synced" { // b: its turn comes after a, in 5 min
		t.Fatalf("after the tick: a %s (audit %v, next %v), b %s", ja.State, audit, ja.AuditNext, jb.State)
	}
	if !strings.Contains(strings.Join(ja.Log, "\n"), "needs a compare-everything copy first") {
		t.Fatalf("the log does not say why:\n%s", strings.Join(ja.Log, "\n"))
	}
	// The compare ends well: the planned cutover then needs none.
	m.mu.Lock()
	m.passDone(ja, &transfer.SendResult{Memo: tracked, Disks: []transfer.DiskStats{{Disk: 0, Size: 10 * gb}}}, "")
	need, _ := m.compareFirst(ja)
	m.mu.Unlock()
	if need || ja.AuditNext {
		t.Fatalf("after the compare: need %v, audit next %v", need, ja.AuditNext)
	}
}

// unprovenRecord makes a kind's record of writes unproven for one test:
// the tests of the rule for an unproven record (checked by default, a
// compare before the cutover) say so themselves, whichever source's
// record is proven in the platform table today.
func unprovenRecord(t *testing.T, kind string) {
	t.Helper()
	for i := range platform.Features {
		f := &platform.Features[i]
		if f.Route == kind && f.ID == platform.RecordWrites {
			was := f.Support
			f.Support = platform.Untested
			t.Cleanup(func() { f.Support = was })
			return
		}
	}
	t.Fatalf("no record of writes in the platform table for %q", kind)
}
