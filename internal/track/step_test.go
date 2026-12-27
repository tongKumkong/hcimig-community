package track

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

func mustStep(t *testing.T, tr *Tracker, since string) Stepped {
	t.Helper()
	r := tr.Step([]string{"sda"}, []string{since})
	if len(r) != 1 || r[0].Err != nil || r[0].Token == "" {
		t.Fatalf("step: %+v", r)
	}
	return r[0]
}

// A step says what must be read again and, apart from it, which of these
// places were written to again since the step before: a write that was only
// finished in between is to be read again, but it is no write of a later
// moment.
func TestStepSaysWhatWasWrittenAndWhatBegan(t *testing.T) {
	tr, k, sys := startFake(t)
	c0 := mustCut(t, tr)
	k.emit(bio("8,0", "WS", 0, 8), rq("8,0", "WS", 0, 8), bio("8,0", "W", 1<<20, 8))
	sys.counters(8, 0)
	s1 := mustStep(t, tr, c0)
	if want := []transfer.Extent{ext(0, Granularity), ext(1<<29, Granularity)}; !reflect.DeepEqual(s1.Written, want) {
		t.Fatalf("written since the pass's cut: %v, want %v", s1.Written, want)
	}
	// The second write is finished now, and a new one begins elsewhere.
	k.emit(rq("8,0", "W", 1<<20, 8), bio("8,0", "W", 4096, 8))
	sys.counters(16, 0)
	s2 := mustStep(t, tr, s1.Token)
	if want := []transfer.Extent{ext(4096*512, Granularity), ext(1<<29, Granularity)}; !reflect.DeepEqual(s2.Written, want) {
		t.Fatalf("written since the first step: %v, want %v", s2.Written, want)
	}
	if want := []transfer.Extent{ext(4096*512, Granularity)}; !reflect.DeepEqual(s2.Begun, want) {
		t.Fatalf("begun since the first step: %v, want %v", s2.Begun, want)
	}
	if s2.At.Before(s1.At) || time.Since(s2.At) > time.Minute {
		t.Fatalf("the moments of the steps: %v, then %v", s1.At, s2.At)
	}
	s3 := mustStep(t, tr, s2.Token)
	if len(s3.Written)+len(s3.Begun) != 0 {
		t.Fatalf("nothing was written: %+v", s3)
	}
}

// A kernel without instances tells the moment of a step itself, however much is still to
// be read before it. So nothing but its two marks is asked for: each one has the kernel
// ask all CPUs, and the shorter the steps are, the sooner one comes without a write.
func TestStepOfAnOldKernel(t *testing.T) {
	tr, k, sys := startFake(t)
	k.mu.Lock()
	k.isOld = true
	k.mu.Unlock()
	c := mustCut(t, tr)
	k.mu.Lock()
	k.marks = nil
	k.before = func(m string) {
		if strings.HasPrefix(m, "hcimig-cut ") { // written before, and only read now
			k.emit(bio("8,0", "W", 0, 8), rq("8,0", "W", 0, 8))
		}
	}
	k.mu.Unlock()
	sys.counters(8, 0)
	s := mustStep(t, tr, c)
	k.mu.Lock()
	marks := k.marks
	k.before = nil
	k.mu.Unlock()
	if len(marks) != 2 {
		t.Errorf("the marks of a step: %q", marks)
	}
	if want := []transfer.Extent{ext(0, Granularity)}; !reflect.DeepEqual(s.Begun, want) {
		t.Errorf("begun up to the step: %v, want %v", s.Begun, want)
	}
	if s = mustStep(t, tr, s.Token); len(s.Written)+len(s.Begun) != 0 {
		t.Errorf("nothing was written since: %+v", s)
	}
}

// A final copy makes hundreds of steps. An earlier copy's cut must still
// answer afterwards: when the final copy breaks off, the next one asks from
// there, and would compare whole disks otherwise.
func TestStepsLeaveTheEarlierCutsAlone(t *testing.T) {
	tr, k, sys := startFake(t)
	good := mustCut(t, tr)
	k.emit(bio("8,0", "W", 0, 8), rq("8,0", "W", 0, 8))
	sys.counters(8, 0)
	c0 := mustCut(t, tr)
	tok, n := c0, uint64(8)
	for i := 1; i <= 10*keepCuts; i++ {
		k.emit(bio("8,0", "W", uint64(i)*2048, 8))
		n += 8
		sys.counters(n, 0)
		s := mustStep(t, tr, tok)
		if want := []transfer.Extent{ext(int64(i)<<20, Granularity)}; !reflect.DeepEqual(s.Written, want) {
			t.Fatalf("step %d: %v, want %v", i, s.Written, want)
		}
		tok = s.Token
	}
	all, err := tr.Since("sda", good)
	if err != nil || len(all) != 10*keepCuts+1 {
		t.Fatalf("since the last good copy: %d areas, %v", len(all), err)
	}
	during, err := tr.Since("sda", c0)
	if err != nil || len(during) != 10*keepCuts {
		t.Fatalf("since this copy's cut: %d areas, %v", len(during), err)
	}
	// And the next copy's cut goes on from there.
	k.emit(bio("8,0", "W", 1<<20, 8))
	sys.counters(n+8, 0)
	mustCut(t, tr)
	if e, err := tr.Since("sda", tok); err != nil || !reflect.DeepEqual(e, []transfer.Extent{ext(1<<29, Granularity)}) {
		t.Fatalf("since the last step: %v %v", e, err)
	}
}

// A step in which the kernel lost events is not known, and neither is
// anything that spans it; the steps after it are believed again.
func TestStepWithLostEvents(t *testing.T) {
	tr, k, sys := startFake(t)
	c0 := mustCut(t, tr)
	s1 := mustStep(t, tr, c0)
	k.emit(bio("8,0", "W", 0, 8), rq("8,0", "W", 0, 8), "CPU:1 [LOST 3 EVENTS]")
	sys.counters(8, 0)
	r := tr.Step([]string{"sda"}, []string{s1.Token})[0]
	if r.Err == nil || r.Token == "" {
		t.Fatalf("events were lost: %+v", r)
	}
	k.emit(bio("8,0", "W", 2048, 8))
	sys.counters(16, 0)
	s3 := mustStep(t, tr, r.Token)
	if !reflect.DeepEqual(s3.Written, []transfer.Extent{ext(1<<20, Granularity)}) {
		t.Fatalf("after the loss: %v", s3.Written)
	}
	if _, err := tr.Since("sda", c0); err == nil {
		t.Fatal("an answer over the steps in which events were lost")
	}
}

// A disk without completion events (md, device-mapper): a write that was
// handed over some steps ago may reach the disk only now, and nothing says
// so. Its area is named again for a while, but not as begun.
func TestStepNamesWritesPerhapsStillOnTheirWay(t *testing.T) {
	tr, k, sys := startFake(t)
	c0 := mustCut(t, tr)
	k.emit(bio("8,0", "W", 0, 8))
	sys.counters(8, 0)
	s := mustStep(t, tr, c0)
	for i := 0; i < 5; i++ {
		s = mustStep(t, tr, s.Token)
		if !reflect.DeepEqual(s.Written, []transfer.Extent{ext(0, Granularity)}) || len(s.Begun) != 0 {
			t.Fatalf("step %d after the write: %+v", i, s)
		}
	}
	later(tr)
	if s = mustStep(t, tr, mustStep(t, tr, s.Token).Token); len(s.Written) != 0 {
		t.Fatalf("long after the write: %+v", s)
	}
}

// However fast the steps follow each other, what may still be on its way is kept
// in a few sets of areas: a write is named for lateFor after the step that it
// came before, and for a quarter of that longer at the most.
func TestFastStepsKeepWhatIsOnItsWayInAFewSets(t *testing.T) {
	for each, steps := range map[time.Duration]int{10 * time.Millisecond: 400, 130 * time.Millisecond: 40, 800 * time.Millisecond: 10, lateFor: 4} {
		tr, k, sys := startFake(t)
		began, tok := time.Now(), mustCut(t, tr)
		for i := 1; i <= steps; i++ {
			k.emit(bio("8,0", "W", uint64(i)*2048, 8))
			sys.counters(uint64(i)*8, 0)
			if err := tr.ping(10 * time.Second); err != nil {
				t.Fatal(err)
			}
			s := mustStep(t, tr, tok)
			tok = s.Token
			for j := 1; j <= i; j++ {
				age := time.Duration(i-1-j) * each // from step j to the one before this
				in := holds(s.Written, wrote{off: uint64(j) << 20, n: 4096})
				if !in && age+time.Since(began) < lateFor || in && age >= lateFor*5/4 {
					t.Fatalf("a step every %v: at step %d the write before step %d is named: %v", each, i, j, in)
				}
			}
			tr.mu.Lock()
			late := tr.disks["sda"].late
			for x := range late { // the time until the next step
				late[x].first, late[x].end = late[x].first.Add(-each), late[x].end.Add(-each)
			}
			tr.mu.Unlock()
			if len(late) > 5 {
				t.Fatalf("a step every %v: %d sets are kept", each, len(late))
			}
		}
	}
}

// Several disks are cut at one moment, and a disk that cannot be answered
// for does not take the others with it.
func TestStepOfSeveralDisks(t *testing.T) {
	tr, k, sys := startFake(t)
	sys.disk("sdb", "8:16")
	if err := tr.Add("sdb"); err != nil {
		t.Fatal(err)
	}
	toks, errs := tr.CutDisks([]string{"sda", "sdb"})
	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	k.emit(bio("8,0", "W", 0, 8), bio("8,16", "W", 2048, 8))
	r := tr.Step([]string{"sda", "sdb", "sdc"}, []string{toks[0], toks[1], ""})
	if r[0].Err != nil || r[1].Err != nil || r[2].Err == nil {
		t.Fatalf("%+v", r)
	}
	if !reflect.DeepEqual(r[0].Written, []transfer.Extent{ext(0, Granularity)}) || !reflect.DeepEqual(r[1].Written, []transfer.Extent{ext(1<<20, Granularity)}) {
		t.Fatalf("%+v", r)
	}
	if !r[0].At.Equal(r[1].At) {
		t.Fatalf("two moments: %v and %v", r[0].At, r[1].At)
	}
}

// later lets the time pass in which a write may still be on its way.
func later(tr *Tracker) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	for _, d := range tr.disks {
		for i := range d.late {
			d.late[i].end = d.late[i].end.Add(-lateFor)
		}
	}
}

// disk adds a second whole disk without partitions.
func (s *fakeSys) disk(name, dev string) {
	s.file(name+"/dev", dev)
	s.file(name+"/size", "2097152")
	s.file(name+"/queue/iostats", "1")
	s.file(name+"/inflight", "       0        0")
	s.file(name+"/stat", fmt.Sprintf("100 0 800 10 50 0 %d 20 0 30 30 5 0 %d 1 0 0", 0, 0))
}

// md builds a software RAID of the level given on sda or on its partition.
func (s *fakeSys) md(name, dev, level, on string) {
	s.file(map[string]string{"sda": "sda", "sda1": "sda/sda1"}[on]+"/holders/"+name, "")
	s.file(name+"/dev", dev)
	s.file(name+"/md/level", level)
}

// Since 4.12 the kernel shows a bio only once as it is handed over. What a RAID 0
// or linear set hands on to its disks is seen there only when it is done, so a
// write that began while the last round read was taken for an earlier one, and
// the copy called exact. The set's own event tells, or that of the partition it
// lies on: from 4.14 on the set's names the whole disk there and counts from
// where the partition begins (seen with 5.10).
func TestWritesThatARaid0HandsOn(t *testing.T) {
	for _, x := range []struct {
		level, on string
		want      []devNum
	}{{"raid0", "sda", []devNum{{9, 0}}}, {"linear", "sda", []devNum{{9, 0}}}, {"raid1", "sda", nil},
		{"raid0", "sda1", []devNum{{8, 1}}}, {"linear", "sda1", []devNum{{8, 1}}}, {"raid1", "sda1", nil}} {
		level := x.level + " on " + x.on
		k, sys := newFake(), newFakeSys(t)
		sys.md("md0", "9:0", x.level, x.on)
		tr := newTracker(Config{SysBlock: sys.dir, DrainTimeout: 2 * time.Second, Settle: time.Millisecond}.withDefaults(), k, "boot-1")
		t.Cleanup(func() { tr.Close() })
		if err := tr.Add("sda"); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(k.above, x.want) {
			t.Fatalf("%s: the trace shows what %v hand on, want %v", level, k.above, x.want)
		}
		if x.want == nil {
			continue // gives its disks bios of its own
		}
		c0 := mustCut(t, tr)
		k.emit(remap("8,0", "WS", 416, 8, 800), rq("8,0", "WS", 416, 8))
		sys.counters(8, 0)
		s1 := mustStep(t, tr, c0)
		// One finishes in the next stretch, one begins in it and does not end.
		k.emit(remap("8,0", "WS", 1<<20, 8, 0), rq("8,0", "WS", 1<<20, 8), remap("8,0", "WS", 1<<19, 8, 0))
		sys.counters(16, 0)
		s2 := mustStep(t, tr, s1.Token)
		if want := []transfer.Extent{ext(1<<28, Granularity), ext(1<<29, Granularity)}; !reflect.DeepEqual(s2.Begun, want) || s2.Unseen != "" {
			t.Fatalf("%s: begun: %v (%q), want %v", level, s2.Begun, s2.Unseen, want)
		}
		k.emit(rq("8,0", "WS", 1<<19, 8))
		sys.counters(24, 0)
		if s3 := mustStep(t, tr, s2.Token); len(s3.Written) != 1 || len(s3.Begun) != 0 {
			t.Fatalf("%s: a write that was only finished: %+v", level, s3)
		}
	}
}

// A set that is built on a disk while it is tracked is found when the next copy
// begins. A disk that has no requests of its own showed nothing of its writes
// until then.
func TestARaid0BuiltMeanwhile(t *testing.T) {
	for _, requests := range []bool{true, false} {
		tr, k, sys := startFake(t)
		c0 := mustCut(t, tr)
		k.emit(bio("8,0", "W", 0, 8))
		if requests {
			k.emit(rq("8,0", "W", 0, 8))
		}
		sys.counters(8, 0)
		c1 := mustCut(t, tr)
		if _, err := tr.Since("sda", c0); err != nil || k.above != nil {
			t.Fatalf("before: %v, shown %v", err, k.above)
		}
		sys.md("md5", "9:5", "raid0", "sda")
		c2 := mustCut(t, tr)
		if want := []devNum{{9, 5}}; !reflect.DeepEqual(k.above, want) {
			t.Fatalf("the trace shows what %v hand on, want %v", k.above, want)
		}
		if _, err := tr.Since("sda", c1); (err == nil) != requests || err != nil && !strings.Contains(err.Error(), "md5 was built on it") {
			t.Fatalf("requests %v: what was written while it was built: %v", requests, err)
		}
		k.emit(remap("8,0", "W", 4096, 8, 0))
		if requests {
			k.emit(rq("8,0", "W", 4096, 8))
		}
		sys.counters(16, 0)
		mustCut(t, tr)
		l, err := tr.Since("sda", c2)
		if err != nil || len(l) == 0 || l[len(l)-1] != ext(4096*512, Granularity) || requests && len(l) > 1 {
			t.Fatalf("requests %v: what it handed on since: %v %v", requests, l, err)
		}
	}
	// Where the kernel cannot show it, the disk is not tracked.
	k, sys := newFake(), newFakeSys(t)
	k.noRemap = errors.New("no such event")
	sys.md("md0", "9:0", "raid0", "sda1")
	tr := newTracker(Config{SysBlock: sys.dir, Settle: time.Millisecond}.withDefaults(), k, "boot-1")
	defer tr.Close()
	if err := tr.Add("sda"); err == nil || !strings.Contains(err.Error(), "what md0 hands on to it cannot be seen here: no such event") {
		t.Fatalf("a disk whose writes are not all seen is tracked: %v", err)
	}
}

// A layer that shows nothing of what it hands on is said with every step: known
// ones by name, others by writes that end without having begun.
func TestALayerThatHidesItsWrites(t *testing.T) {
	tr, k, sys := startFake(t)
	c := mustCut(t, tr)
	step := func(want string) {
		t.Helper()
		s := mustStep(t, tr, c)
		if c = s.Token; (s.Unseen == "") != (want == "") || !strings.Contains(s.Unseen, want) {
			t.Fatalf("unseen: %q, want %q", s.Unseen, want)
		}
	}
	// Writes that were on their way when the record began, and ordinary ones.
	k.emit(rq("8,0", "W", 0, 4096), bio("8,0", "W", 8192, 2048), rq("8,0", "W", 8192, 2048))
	sys.counters(6144, 0)
	step("")
	k.emit(rq("8,0", "W", 16384, 16384))
	sys.counters(6144+16384, 0)
	step("something hands writes on to sda")

	sys.file("sda/holders/bcache0", "")
	sys.file("bcache0/bcache/state", "no cache")
	c = mustCut(t, tr)
	step("bcache0 hands writes on to sda")
	sys.file("bcache0/bcache/state", "clean")
	k.emit(bio("8,0", "W", 0, 32768), rq("8,0", "W", 0, 32768))
	sys.counters(6144+16384+32768, 0)
	c = mustCut(t, tr)
	step("")
}

// A disk behind a RAID set that does not answer for a while (a path that is
// switched): what was written to the set stays named until it is done, however
// long that takes, and is named once more after it. The set itself shows no
// writes on their way (md before Linux 5.14).
func TestStepWhileADiskBelowDoesNotAnswer(t *testing.T) {
	tr, k, sys := startFake(t)
	below := func(finished, onWay int) {
		sys.file("sda/slaves/sdb/stat", fmt.Sprintf("100 0 800 10 %d 0 0 20 %d 30 30", finished, onWay))
		sys.file("sda/slaves/sdb/inflight", fmt.Sprintf("       0        %d", onWay))
	}
	longAgo := func() {
		later(tr)
		tr.cutMu.Lock()
		for n, w := range tr.disks["sda"].below {
			w.since = w.since.Add(-2 * stallFor)
			tr.disks["sda"].below[n] = w
		}
		tr.cutMu.Unlock()
	}
	below(7, 0)
	s := mustStep(t, tr, mustCut(t, tr))
	k.emit(bio("8,0", "W", 0, 8))
	sys.counters(8, 0)
	below(7, 1)
	for i := 0; i < 4; i++ {
		if s = mustStep(t, tr, s.Token); len(s.Written) != 1 {
			t.Fatalf("step %d: a write that has not reached the disk is not named: %+v", i, s)
		}
		if i > 0 && len(s.Begun) != 0 {
			t.Fatalf("step %d: taken for a new write: %+v", i, s)
		}
		longAgo()
	}
	below(8, 0) // it answers again
	if s = mustStep(t, tr, s.Token); len(s.Written) != 1 {
		t.Fatalf("not named after it reached the disk: %+v", s)
	}
	longAgo()
	mustStep(t, tr, s.Token)
	below(9, 1) // others go on: that is no disk that does not answer
	longAgo()
	s = mustStep(t, tr, mustStep(t, tr, s.Token).Token)
	if s = mustStep(t, tr, s.Token); len(s.Written) != 0 {
		t.Fatalf("named for ever: %+v", s)
	}
}

// A write whose event comes while a step is being made belongs to the stretch
// after it as well: the round that begins there reads what it may not have
// written yet, so the next step names it among the writes that began.
func TestWriteThatBeginsDuringAStep(t *testing.T) {
	tr, k, sys := startFake(t)
	k.emit(rq("8,0", "FF", 0, 0)) // a request-based disk: nothing is carried
	c0 := mustCut(t, tr)
	k.mu.Lock()
	k.before = func(msg string) {
		if strings.HasPrefix(msg, tr.tag) {
			k.emit(bio("8,0", "W", 0, 8), rq("8,0", "W", 0, 8))
		}
	}
	k.mu.Unlock()
	sys.counters(8, 0)
	s1 := mustStep(t, tr, c0)
	k.mu.Lock()
	k.before = nil
	k.mu.Unlock()
	s2 := mustStep(t, tr, s1.Token)
	want := []transfer.Extent{ext(0, Granularity)}
	if !reflect.DeepEqual(s1.Written, want) || !reflect.DeepEqual(s2.Written, want) || !reflect.DeepEqual(s2.Begun, want) {
		t.Fatalf("a write during a step: %+v, then %+v", s1, s2)
	}
}

// fourCPUs: of four, the first and the last have recorded something so far.
func fourCPUs(k *fakeKernel) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.stats = []cpuStat{{read: 5, haveRead: true}, {haveRead: true}, {haveRead: true}, {read: 2, haveRead: true}}
	k.looks = nil
}

func (k *fakeKernel) looked() [][]bool { k.mu.Lock(); defer k.mu.Unlock(); return k.looks }

// Writes that come between the opening of the next stretch and the marker are in
// both, and each of them costs the round. So only the CPUs that can have events
// to wait for are looked at then, and those once.
func TestStepWaitsOnlyForCPUsThatRecorded(t *testing.T) {
	tr, k, _ := startFake(t)
	k.emit(rq("8,0", "FF", 0, 0))
	c0 := mustCut(t, tr)
	fourCPUs(k)
	s := mustStep(t, tr, c0)
	if got, want := k.looked(), [][]bool{nil, {true, false, false, true}, nil}; !reflect.DeepEqual(got, want) {
		t.Fatalf("a step looked at %v, want %v", got, want)
	}
	// A kernel that does not say what was read has all of them waited for.
	fourCPUs(k)
	k.mu.Lock()
	k.stats[1].haveRead = false
	k.mu.Unlock()
	mustStep(t, tr, s.Token)
	for i, l := range k.looked() {
		if l != nil {
			t.Fatalf("look %d left CPUs out: %v", i, l)
		}
	}
}

// A CPU that had recorded nothing may do so just then, and what it recorded
// before the cut may be read after the marker. Such a cut is not gone by, nor is
// the trace compared with the kernel's counters then: they have that write.
func TestCPUThatJoinsDuringAStep(t *testing.T) {
	tr, k, sys := startFake(t)
	k.emit(rq("8,0", "FF", 0, 0))
	s := mustStep(t, tr, mustCut(t, tr))
	fourCPUs(k)
	sys.counters(8, 0)
	k.mu.Lock()
	k.onLook = func() {
		n := len(k.looked())
		if n == 4 { // the first one of the second cut: now it is read
			k.emit(bio("8,0", "W", 0, 8), rq("8,0", "W", 0, 8))
		}
		k.mu.Lock()
		defer k.mu.Unlock()
		switch n {
		case 3: // the look after the marker: it is there, and not read
			k.stats[2].entries = 2
		case 4:
			k.stats[2] = cpuStat{read: 2, haveRead: true}
		}
	}
	k.mu.Unlock()
	s = mustStep(t, tr, s.Token)
	want := []transfer.Extent{ext(0, Granularity)}
	if !reflect.DeepEqual(s.Written, want) || !reflect.DeepEqual(s.Begun, want) {
		t.Fatalf("a write that the marker overtook is not in the step: %+v", s)
	}
	if l := k.looked(); len(l) != 6 || l[4] != nil {
		t.Fatalf("the cut was not made again with all CPUs: %v", l)
	}
	k.mu.Lock()
	k.onLook = nil
	k.mu.Unlock()
	if s = mustStep(t, tr, s.Token); len(s.Begun) != 0 {
		t.Fatalf("nothing was written since: %+v", s)
	}
	if n := len(tr.disks["sda"].hist); n != 2 { // what the first cut ended, and the steps
		t.Fatalf("steps in a row are kept as %d stretches", n)
	}
}
