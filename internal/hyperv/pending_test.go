package hyperv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// listen gives the client a record the test can read.
func listen(c *Client) *bytes.Buffer {
	var said bytes.Buffer
	c.cfg.Trace = trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: &said})
	return &said
}

// askSoon: Hyper-V's log and another product's checkpoint are looked at
// after milliseconds.
func askSoon(t *testing.T) {
	oa, oe := mergeAskAfter, mergeAskEvery
	mergeAskAfter, mergeAskEvery = 10*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { mergeAskAfter, mergeAskEvery = oa, oe })
}

// takenOnTop: another product (a nightly backup) takes its own checkpoint.
func (r *rctFake) takenOnTop() {
	r.fakeHV.mu.Lock()
	defer r.fakeHV.mu.Unlock()
	for _, d := range r.fakeHV.drives {
		old := d["path"].(string)
		nw := strings.TrimSuffix(strings.TrimSuffix(old, ".avhdx"), ".vhdx") + "_BACKUP.avhdx"
		r.fakeHV.parentOf[nw] = old
		d["path"], d["parent"] = nw, old
	}
	r.fakeHV.checkpoints = append(r.fakeHV.checkpoints, map[string]interface{}{"id": "bbbbbbbb-0000-0000-0000-000000000001", "name": "backup product", "type": "Recovery", "drives": []interface{}{}})
}

// allMerged: every checkpoint of others has gone and every file is merged.
func (r *rctFake) allMerged() {
	r.fakeHV.mu.Lock()
	defer r.fakeHV.mu.Unlock()
	for _, d := range r.fakeHV.drives {
		d["path"] = r.bottom(d["path"].(string))
		delete(d, "parent")
	}
	r.fakeHV.checkpoints, r.fakeHV.pending = nil, map[string]int{}
}

// A merge that outlasts the wait (a large differencing file: 30 minutes at
// most) threw the change tracking ids away: the next copy compared
// everything, so its file grew as large and its merge took as long again,
// and no copy of that VM was ever short. The ids now stay on record and the
// next copy finds out which disk each belongs to.
func TestRCTMergeLongerThanTheWaitKeepsTheIDs(t *testing.T) {
	r := newRCTFake(t, "Running")
	r.fakeHV.mergePolls = 1 << 30
	c := rctClient(r, t.TempDir())
	c.cfg.MergeTimeout = 20 * time.Millisecond
	said := listen(c)
	t1, _, _ := rctPass(t, c, nil)
	if strings.Contains(r.opList(), "rct-match") || !strings.Contains(said.String(), "they stay on record, and the next copy asks which disk each belongs to") ||
		!strings.Contains(said.String(), "the next copy reads only what is written from now on") {
		t.Fatalf("ops %s; record:\n%s", r.opList(), said.String())
	}
	for i, tok := range t1 {
		if !c.RecordKept("job-a", tok) {
			t.Fatalf("disk %d: said to have no record, its id is on record", i)
		}
	}
	r.write(bootBase, 4096, 512)
	r.fakeHV.atRest = true
	for _, merged := range []bool{false, true} { // the next copies: that merge failed and the file is still there, and merged meanwhile
		if merged {
			r.allMerged()
		}
		_, ext, errs := rctPass(t, c, t1)
		if errs[0] != nil || errs[1] != nil || fmt.Sprint(ext[0]) != "[{4096 512}]" || len(ext[1]) != 0 {
			t.Fatalf("merged %v: %v %v", merged, ext, errs)
		}
	}
	if !strings.Contains(said.String(), "were not matched to the disks when its copy ended; asked now: 2 of 2 disk(s) have theirs") || r.matches != 1 {
		t.Fatalf("matched %d times; record:\n%s", r.matches, said.String())
	}
}

// A final copy asks about its disks at the same time. Where their ids are matched only then,
// each waits for that: one that looked at the record a moment before would find none for it,
// and be compared whole with the source off.
func TestRCTDisksAreAskedAboutAtTheSameTime(t *testing.T) {
	r := newRCTFake(t, "Running")
	r.fakeHV.mergePolls = 1 << 30
	c := rctClient(r, t.TempDir())
	c.cfg.MergeTimeout = 20 * time.Millisecond
	toks, _, _ := rctPass(t, c, nil)
	r.write(bootBase, 4096, 512)
	r.fakeHV.atRest = true
	r.allMerged()
	c.cfg.Runner = RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		if op == "rct-match" {
			time.Sleep(100 * time.Millisecond)
		}
		return r.Run(ctx, op, script)
	})
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	errs := make([]error, len(s.Disks))
	var wg sync.WaitGroup
	for i, d := range s.Disks {
		wg.Add(1)
		go func(i int, ct transfer.ChangeTracker) {
			defer wg.Done()
			_, errs[i] = ct.ChangedSince(toks[i])
		}(i, d.(transfer.ChangeTracker))
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("disk %d of %d: %v", i, len(errs), err)
		}
	}
	if r.matches != 1 {
		t.Errorf("matched %d times", r.matches)
	}
}

// The first disk has the others asked about with it. Where the last copy's point has an id for
// that one alone, those of an older point are matched for the others then, and a disk whose
// turn comes meanwhile waits for that too.
func TestRCTADiskWaitsWhileAnOlderPointIsMatched(t *testing.T) {
	r := &rctFake{fakeHV: newFake(t, 1, "Running"), rps: map[string]int{}, fail: map[string]error{}, names: map[string]string{}, vms: map[string]string{}}
	r.fakeHV.vm["version"] = "9.0"
	c := rctClient(r, t.TempDir())
	r.fakeHV.mergePolls, c.cfg.MergeTimeout = 1<<30, 20*time.Millisecond
	rctPass(t, c, nil) // its ids stay unmatched
	r.allMerged()
	r.fakeHV.mergePolls, c.cfg.MergeTimeout = 2, time.Minute
	toks, _, _ := rctPass(t, c, nil)
	l, err := c.ledgerLoad(vmID, "job-a")
	if err != nil || len(l.Entries) != 2 || len(l.Entries[0].IDs) == 0 || !l.Entries[1].complete() {
		t.Fatalf("on record: %+v %v", l, err)
	}
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i, d := range s.Disks {
		if _, _, slot, _ := parseRCTToken(d.(transfer.ChangeTracker).ChangeToken()); i > 0 {
			of := l.Entries[1].Disks[slot]
			of.RCT = ""
			l.Entries[1].Disks[slot] = of
		}
	}
	if err := c.ledgerSave(l, ledgerName(vmID, "job-a")); err != nil {
		t.Fatal(err)
	}
	matching, once := make(chan struct{}), sync.Once{}
	c.cfg.Runner = RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		if op == "rct-match" {
			once.Do(func() { close(matching) })
			time.Sleep(100 * time.Millisecond)
		}
		return r.Run(ctx, op, script)
	})
	first := make(chan error, 1)
	go func() {
		_, err := s.Disks[0].(transfer.ChangeTracker).ChangedSince(toks[0])
		first <- err
	}()
	select {
	case <-matching:
	case err := <-first:
		t.Fatalf("no ids were matched for the other disks: %v", err)
	}
	for i := 1; i < len(s.Disks); i++ {
		if _, err := s.Disks[i].(transfer.ChangeTracker).ChangedSince(toks[i]); err != nil {
			t.Errorf("disk %d: %v", i, err)
		}
	}
	if err := <-first; err != nil {
		t.Errorf("disk 0: %v", err)
	}
}

// The reader ends while it waits for the merge (the host is restarted, the
// process killed): what the conversion gave is on record by then.
func TestRCTReaderEndsInTheMergeWait(t *testing.T) {
	r := newRCTFake(t, "Running")
	dir := t.TempDir()
	c := rctClient(r, dir)
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	var toks []string
	for _, d := range s.Disks {
		toks = append(toks, d.(transfer.ChangeTracker).ChangeToken())
	}
	seen := make(chan bool, 1)
	r.fakeHV.onOp = func(op string) {
		if op == "status" { // the first look at the merge: another program reads the record
			l, _ := rctClient(r, dir).ledgerLoad(vmID, "job-a")
			select {
			case seen <- l != nil && len(l.Entries) == 1 && len(l.Entries[0].IDs) == 2 && l.Entries[0].RefPoint != "":
			default:
			}
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	r.fakeHV.onOp = nil
	if !<-seen {
		t.Fatal("while the merge is waited for the reference point and its ids are not on record")
	}
}

// A nightly backup takes its own checkpoint while hcimig reads, and still
// holds it when hcimig is done: the drive then writes to the backup's file,
// and the copy waited 30 minutes for it to come back and lost its ids.
func TestRCTAnotherProductsCheckpointOnTop(t *testing.T) {
	askSoon(t)
	r := newRCTFake(t, "Running")
	c := rctClient(r, "")
	c.cfg.MergeTimeout = time.Minute
	said := listen(c)
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	var toks []string
	for _, d := range s.Disks {
		toks = append(toks, d.(transfer.ChangeTracker).ChangeToken())
	}
	r.takenOnTop()
	t0 := time.Now()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d > 10*time.Second {
		t.Fatalf("waited %s for a file that lies under another checkpoint", d)
	}
	if !strings.Contains(said.String(), "another checkpoint was taken on the VM while hcimig's held its disks") {
		t.Fatalf("record:\n%s", said.String())
	}
	r.allMerged() // the backup ends
	r.write(bootBase, 4096, 512)
	_, ext, errs := rctPass(t, c, toks)
	if errs[0] != nil || errs[1] != nil || fmt.Sprint(ext[0]) != "[{4096 512}]" {
		t.Fatalf("the copy after the backup: %v %v", ext, errs)
	}
}

// The other checkpoint stays, and Hyper-V has merged hcimig's file under it:
// that is over, and the ids are matched at once.
func TestRCTMergedUnderAnotherCheckpoint(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, "")
	c.cfg.MergeTimeout = time.Minute
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	r.fakeHV.mu.Lock()
	r.fakeHV.merged = map[string]bool{}
	for _, d := range r.fakeHV.drives {
		r.fakeHV.merged[d["path"].(string)] = true
	}
	r.fakeHV.mu.Unlock()
	r.takenOnTop()
	t0 := time.Now()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d > 10*time.Second || r.matches != 1 {
		t.Fatalf("waited %s, matched %d times", d, r.matches)
	}
}

// No id of the last copy's point fits a disk: the older point's answer holds
// everything written since then, so the next copy asks from that one. Three
// points stay while neither of the newest two has an id for every disk.
func TestRCTAsksFromAnOlderPoint(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, t.TempDir())
	said := listen(c)
	rctPass(t, c, nil) // rp-1: good
	r.write(bootBase, 4096, 512)
	r.badIDs = true
	t2, _, _ := rctPass(t, c, nil) // rp-2: no id fits
	for i, tok := range t2 {
		if !c.RecordKept("job-a", tok) {
			t.Fatalf("disk %d: said to have no record, the older point has one", i)
		}
	}
	r.write(bootBase, 8192, 512)
	t3, ext, errs := rctPass(t, c, t2) // rp-3: no id fits either
	if errs[0] != nil || errs[1] != nil || fmt.Sprint(ext[0]) != "[{4096 512} {8192 512}]" {
		t.Fatalf("asked from the older point: %v %v", ext, errs)
	}
	if !strings.Contains(said.String(), "for those the next copy asks from the reference point of an earlier good copy") || !strings.Contains(said.String(), "Hyper-V is asked from the older reference point Microsoft:rp-1") {
		t.Fatalf("record:\n%s", said.String())
	}
	if good, _ := unfinishedPoints(c); len(good) != 3 || good[0].ID != "Microsoft:rp-1" || len(r.destroys) != 0 {
		t.Fatalf("kept %+v, destroyed %v", good, r.destroys)
	}
	r.badIDs = false
	_, ext, errs = rctPass(t, c, t3)
	if errs[0] != nil || fmt.Sprint(ext[0]) != "[{4096 512} {8192 512}]" {
		t.Fatalf("the copy after that: %v %v", ext, errs)
	}
	// With ids again, the two newest are enough.
	if good, _ := unfinishedPoints(c); len(good) != 2 || fmt.Sprint(r.destroys) != "[Microsoft:rp-1 Microsoft:rp-2]" {
		t.Fatalf("kept %+v, destroyed %v", good, r.destroys)
	}
}

// The other way round is never done: a newer point leaves out what was
// written between the copy the new VM holds and that point.
func TestRCTNeverAsksFromANewerPoint(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, "")
	r.badIDs = true
	t1, _, _ := rctPass(t, c, nil)
	for i, tok := range t1 {
		if c.RecordKept("job-a", tok) {
			t.Fatalf("disk %d: said to be on record, no id fits and there is no older point", i)
		}
	}
	r.write(bootBase, 4096, 512)
	r.badIDs = false
	rctPass(t, c, nil)
	_, _, errs := rctPass(t, c, t1)
	for i, err := range errs {
		if err == nil || !strings.Contains(err.Error(), "no older reference point on record has one") {
			t.Fatalf("disk %d: %v", i, err)
		}
	}
}

// The conversion of a good copy's checkpoint fails (another backup was at
// work): the copy leaves no point of its own, and the one before answers
// for it.
func TestRCTFailedConversionIsCoveredByTheOneBefore(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, t.TempDir())
	said := listen(c)
	rctPass(t, c, nil)
	r.write(bootBase, 4096, 512)
	r.fail["rct-convert"] = errors.New("ConvertToReferencePoint failed with code 32775")
	t2, _, _ := rctPass(t, c, nil)
	delete(r.fail, "rct-convert")
	if !strings.Contains(said.String(), "the next copy asks Hyper-V from the reference point of an earlier good copy") || !c.RecordKept("job-a", t2[0]) {
		t.Fatalf("record:\n%s", said.String())
	}
	r.write(bootBase, 8192, 512)
	t3, ext, errs := rctPass(t, c, t2)
	if errs[0] != nil || errs[1] != nil || fmt.Sprint(ext[0]) != "[{4096 512} {8192 512}]" {
		t.Fatalf("%v %v", ext, errs)
	}
	// Once a newer good copy has its own point, the old one goes as ever,
	// and with it what it answered for.
	rctPass(t, c, t3)
	if c.RecordKept("job-a", t2[0]) {
		t.Fatal("a copy whose covering point is destroyed is said to be on record")
	}
	if _, _, errs := rctPass(t, c, t2); errs[0] == nil {
		t.Fatal("asked for a copy no point on record is older than")
	}
}

// An update goes wrong and the VM is set back to the checkpoint taken before
// it, after a copy had read the updated disks. What was written in between is
// undone: the new VM holds it, and the point of the copy before the checkpoint
// has no word of it. Whatever kept the last copy from having ids of its own,
// that older point must not answer for it.
func TestRCTAVMSetBackToACheckpointComparesWhole(t *testing.T) {
	for _, tc := range []struct {
		name  string
		last  func(r *rctFake, c *Client) // before the copy that read the updated disks
		after func(r *rctFake, c *Client)
		kept  bool // that copy says that the next one can be short
		why   string
	}{
		{"its merge outlasts the wait",
			func(r *rctFake, c *Client) { r.fakeHV.mergePolls = 1 << 30; c.cfg.MergeTimeout = 20 * time.Millisecond },
			func(r *rctFake, c *Client) { r.fakeHV.mergesEnd() }, true, "does not know the change tracking id"},
		{"no id fits when it ends",
			func(r *rctFake, c *Client) { r.badIDs = true },
			func(r *rctFake, c *Client) { r.badIDs = false }, false, "may have been set back to a checkpoint taken after that point"},
		{"its checkpoint is not converted",
			func(r *rctFake, c *Client) {
				r.fail["rct-convert"] = errors.New("ConvertToReferencePoint failed with code 32775")
			},
			func(r *rctFake, c *Client) { delete(r.fail, "rct-convert") }, false, "no reference point is on record"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRCTFake(t, "Running")
			c := rctClient(r, t.TempDir())
			rctPass(t, c, nil)
			r.write(bootBase, 4096, 512)
			before := r.seq
			r.takenOnTop() // "before the update"
			r.write(bootBase, 8192, 512)
			tc.last(r, c)
			t2, _, _ := rctPass(t, c, nil)
			tc.after(r, c)
			if c.RecordKept("job-a", t2[1]) != tc.kept {
				t.Fatalf("record kept: %v", !tc.kept)
			}
			r.setBack(before)
			_, ext, errs := rctPass(t, c, t2)
			for i, err := range errs {
				if err == nil || !strings.Contains(err.Error(), tc.why) {
					t.Fatalf("disk %d: %v, %v", i, ext[i], err)
				}
			}
		})
	}
}

// A final copy whose point went on record must not hold up the cutover: the
// merge of its checkpoint goes on beside it, and a new copy of the VM ends
// the waiting.
func TestRCTFinalCopyDoesNotWaitForTheMerge(t *testing.T) {
	r := newRCTFake(t, "Running")
	r.fakeHV.mergePolls = 1 << 30
	c := rctClient(r, t.TempDir())
	c.cfg.MergeTimeout = time.Minute
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a", Final: true})
	if err != nil {
		t.Fatal(err)
	}
	tok := s.Disks[0].(transfer.ChangeTracker).ChangeToken()
	last := []string{tok, s.Disks[1].(transfer.ChangeTracker).ChangeToken()}
	t0 := time.Now()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d > 5*time.Second {
		t.Fatalf("the final copy's end waited %s for the merge", d)
	}
	if !c.RecordKept("job-a", tok) {
		t.Fatal("the final copy's point is not on record")
	}
	r.write(bootBase, 4096, 512)
	r.fakeHV.mu.Lock()
	r.fakeHV.onOp = func(op string) {
		if op == "inventory" { // the new copy has begun
			r.fakeHV.mergesEnd()
		}
	}
	r.fakeHV.mu.Unlock()
	t0 = time.Now()
	_, ext, errs := rctPass(t, c, last)
	if d := time.Since(t0); d > 5*time.Second || errs[0] != nil || fmt.Sprint(ext[0]) != "[{4096 512}]" {
		t.Fatalf("the copy after a final one took %s: %v %v", d, ext, errs)
	}
}

// The files of a disk were moved between two copies (Move-VMStorage, SCVMM
// does it by itself): that Hyper-V's record covers the move is not proven.
// A checkpoint of a person that lies between them is no other disk.
func TestRCTMovedDiskFileComparesWhole(t *testing.T) {
	r := newRCTFake(t, "Running")
	c := rctClient(r, "")
	t1, _, _ := rctPass(t, c, nil)
	r.takenOnTop() // somebody's checkpoint: the disk is read from its file now
	t2, _, errs := rctPass(t, c, t1)
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("a checkpoint taken by somebody else: %v", errs)
	}
	r.allMerged() // and gone again
	t3, _, errs := rctPass(t, c, t2)
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("that checkpoint removed: %v", errs)
	}
	r.fakeHV.mu.Lock()
	for _, d := range r.fakeHV.drives {
		d["path"] = strings.Replace(d["path"].(string), `D:\VMs`, `E:\moved`, 1)
	}
	r.fakeHV.mu.Unlock()
	_, _, errs = rctPass(t, c, t3)
	for i, err := range errs {
		if err == nil || !strings.Contains(err.Error(), `was read from D:\VMs\erp-hv\`) {
			t.Fatalf("disk %d: %v", i, err)
		}
	}
}

// Hyper-V's log: a merge that was interrupted (19090) is as over as one that
// failed (19100), unless a newer event says that it runs again or is done.
func TestMergeQuestionKnowsAnInterruptedMerge(t *testing.T) {
	s := scriptMergeFailed(vmID, 30)
	for _, want := range []string{"Id=19070,19080,19090,19100;", "$ev[0].Id -eq 19100 -or $ev[0].Id -eq 19090", "Sort-Object TimeCreated -Descending"} {
		if !strings.Contains(s, want) {
			t.Fatalf("%q is not in\n%s", want, s)
		}
	}
}

// What Hyper-V is doing is read from numbers and names, not from a text in
// the language of the host.
func TestDoing(t *testing.T) {
	for _, tc := range []struct {
		ops  string
		want string
	}{
		{"2", ""}, {"2 32772", "merging"}, {"11 32774 InService MigratingVirtualMachine", "move"}, {"Ok BackingUpVirtualMachine", "backup"},
		{"StorageMigrationPhaseOne", "storage"}, {"32771", ""}, {"2 40000", ""}, {"", ""},
	} {
		k, w := doing(strings.Fields(tc.ops))
		if (tc.want == "") != (len(k) == 0) || (tc.want != "" && !k[tc.want]) || len(w) != len(k) {
			t.Errorf("%q: %v %v", tc.ops, k, w)
		}
	}
	if st := (&psStatus{Status: "Die Datenträger werden zusammengeführt", Ops: list[string]{"2", "32772"}}); !st.merging() {
		t.Error("a merge on a host in another language is not seen")
	}
}
