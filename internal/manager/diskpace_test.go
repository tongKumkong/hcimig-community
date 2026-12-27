package manager

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// withDisks: a machine on that host, with so many disks.
func (w *paceWorld) withDisks(id, host string, disks int) *Job {
	j := w.job(id, host)
	m := w.m.Nodes[j.SourceNode].Machine
	for i := 0; i < disks; i++ {
		m.Disks = append(m.Disks, inventory.Disk{Name: fmt.Sprint("disk", i), Size: 1 << 40})
	}
	return j
}

// disks is one look at how many disks these may read at once.
func (w *paceWorld) disks(js ...*Job) string {
	w.m.diskTick()
	var s []string
	for _, j := range js {
		s = append(s, fmt.Sprint(j.disksAtOnce))
	}
	return strings.Join(s, " ")
}

// Each disk that is read at once counts like a copy of its own at every limit.
func TestDisksAtOnceKeepToTheLimitsOfCopies(t *testing.T) {
	for _, c := range []struct {
		name string
		make func(w *paceWorld) []*Job
		want string
	}{
		{"a copy that has its host for itself", func(w *paceWorld) []*Job {
			a := w.withDisks("a", "esx1", 5)
			w.start(a)
			return []*Job{a}
		}, "4"},
		{"one disk: nothing to say", func(w *paceWorld) []*Job {
			a := w.withDisks("a", "esx1", 1)
			w.start(a)
			return []*Job{a}
		}, "0"},
		{"a machine waits for its turn", func(w *paceWorld) []*Job {
			a, b := w.withDisks("a", "esx1", 5), w.withDisks("b", "esx1", 5)
			w.start(a)
			w.start(b)
			return []*Job{a}
		}, "1"},
		{"a PC that is away waits", func(w *paceWorld) []*Job {
			a, b := w.withDisks("a", "esx1", 5), w.withDisks("b", "esx1", 5)
			w.start(a)
			w.start(b)
			n := w.m.Nodes[b.SourceNode]
			n.AgentFiles, n.Machine.Platform, n.LastSeen = &inventory.AgentFiles{InGuest: true}, "windows", time.Now().Add(-time.Hour)
			return []*Job{a}
		}, "4"},
		{"two copies on a host that takes two", func(w *paceWorld) []*Job {
			a, b := w.withDisks("a", "esx1", 5), w.withDisks("b", "esx1", 5)
			w.m.paceOf("vmware/esx1").Limit = 2
			w.start(a)
			w.start(b)
			return []*Job{a, b}
		}, "2 2"},
		{"one more copy is on trial", func(w *paceWorld) []*Job {
			a, b := w.withDisks("a", "esx1", 5), w.withDisks("b", "esx1", 5)
			w.start(a)
			w.measure("vmware/esx1", 50, 20)
			w.start(b)
			if !running(b) {
				w.t.Fatal("it was not tried")
			}
			return []*Job{a, b}
		}, "1 1"},
		{"one more was too many a moment ago", func(w *paceWorld) []*Job {
			a := w.withDisks("a", "esx1", 5)
			hp := w.m.paceOf("vmware/esx1")
			hp.Limit, hp.note, hp.next = 1, &paceNote{Kind: "back", N: 1}, w.now.Add(time.Minute)
			w.start(a)
			return []*Job{a}
		}, "1"},
		{"one more was too many long ago", func(w *paceWorld) []*Job {
			a := w.withDisks("a", "esx1", 5)
			hp := w.m.paceOf("vmware/esx1")
			hp.Limit, hp.note, hp.next = 1, &paceNote{Kind: "back", N: 1}, w.now.Add(-time.Minute)
			w.start(a)
			return []*Job{a}
		}, "4"},
		{"a person set one copy per host", func(w *paceWorld) []*Job {
			w.m.Options.CopiesPerHost = 1
			a := w.withDisks("a", "esx1", 5)
			w.start(a)
			return []*Job{a}
		}, "1"},
		{"a person set two at the most", func(w *paceWorld) []*Job {
			w.m.Options.CopiesPerHostMax = 2
			a := w.withDisks("a", "esx1", 5)
			w.start(a)
			return []*Job{a}
		}, "2"},
		{"a wave of three at a time, two run", func(w *paceWorld) []*Job {
			w.m.Waves = map[string]*Wave{"w": {Name: "w", MaxCopies: 3}}
			a, b := w.withDisks("a", "esx1", 5), w.withDisks("b", "esx2", 5)
			a.Wave, b.Wave = "w", "w"
			w.start(a)
			w.start(b)
			return []*Job{a, b}
		}, "1 1"},
		{"a final copy", func(w *paceWorld) []*Job {
			w.m.Options.CopiesPerHost = 1
			a := w.withDisks("a", "esx1", 5)
			w.start(a)
			a.State, a.final, a.Wave = "cutover", true, "w"
			w.m.Waves = map[string]*Wave{"w": {Name: "w", MaxCopies: 3}}
			return []*Job{a}
		}, "4"},
		{"three copies from one SCP, one from another", func(w *paceWorld) (js []*Job) {
			for i, id := range []string{"a", "b", "c", "d"} {
				j := w.withDisks(id, fmt.Sprint("node", i), 5)
				n := w.m.Nodes[j.SourceNode]
				n.Machine.Platform, n.Conn = "scp", "scp1"
				if id == "d" {
					n.Conn = "scp2"
				}
				w.m.paceOf(w.m.storeKey(j)).roomy = true
				w.start(j)
				js = append(js, j)
			}
			return js
		}, "2 2 2 4"},
	} {
		w := newPaceWorld(t)
		w.m.mu.Lock()
		if got := w.disks(c.make(w)...); got != c.want {
			t.Errorf("%s: %s disks at once, want %s", c.name, got, c.want)
		}
		w.m.mu.Unlock()
	}
}

// Four copies to one datastore have it full with a disk each. Each may read more once it
// shows that they hardly wait for it, and not when they do, nor soon after that.
func TestDisksAtOnceOnADatastore(t *testing.T) {
	w := newFlowWorld(t, 4)
	for _, j := range w.js {
		w.m.Nodes[j.SourceNode].Machine.Disks = make([]inventory.Disk, 3)
	}
	w.order(w.js...)
	if got := w.disks(w.js...); got != "1 1 1 1" {
		t.Fatalf("at the beginning: %s", got)
	}
	w.run(2*time.Minute, 7000, 30, 10)
	if got := w.disks(w.js...); got != "4 4 4 4" {
		t.Fatalf("they hardly wait for it: %s", got)
	}
	w.run(2*time.Minute, 4000, 2000, 10)
	if got := w.disks(w.js...); got != "4 4 4 4" {
		t.Fatalf("they wait a little: %s", got)
	}
	w.run(2*time.Minute, 1000, 6000, 10)
	if got := w.disks(w.js...); got != "1 1 1 1" {
		t.Fatalf("they wait for it: %s", got)
	}
	w.run(10*time.Minute, 7000, 30, 10)
	if got := w.disks(w.js...); got != "1 1 1 1" {
		t.Fatalf("ten minutes later: %s", got)
	}
	w.run(paceBackoff, 7000, 30, 10)
	if got := w.disks(w.js...); got != "4 4 4 4" {
		t.Fatalf("half an hour later: %s", got)
	}
}

// diskHost is a host whose disks give so much each, and so much all together, to copies
// that read as many disks at once as they may and as bring more.
type diskHost struct {
	*paceWorld
	key       string
	each, all float64          // MB/s
	left      map[*Job]float64 // MB
	most      int              // disks read at once through the host
}

// run lets d pass. deaf: the copies do not hear how many disks they may read.
func (h *diskHost) run(d time.Duration, deaf bool) {
	for t := time.Duration(0); t < d; t += 3 * time.Second {
		h.now = h.now.Add(3 * time.Second)
		disks, at := 0, map[*Job]int{}
		for j := range h.left {
			if !running(j) {
				continue
			}
			at[j] = 1
			if p := j.Progress; p != nil {
				at[j] = p.AtOnce
			}
			may := j.disksAtOnce
			if deaf {
				may = copyDisks
			}
			if at[j] < may && h.each*float64(at[j]) < h.all {
				at[j]++
			} else if at[j] > may && may > 0 {
				at[j] = may
			}
			disks += at[j]
		}
		if disks > h.most {
			h.most = disks
		}
		rate := h.each // of a disk
		if r := h.all / float64(disks); r < rate {
			rate = r
		}
		for j, n := range at {
			p := transfer.Progress{Phase: "syncing", TotalSize: 1 << 50}
			if j.Progress != nil {
				p = *j.Progress
			}
			mb := 3 * rate * float64(n)
			if mb > h.left[j] {
				mb = h.left[j]
			}
			h.left[j] -= mb
			p.TotalDone, p.Scanned, p.ReadBytes = p.TotalDone+int64(mb*1e6), p.Scanned+int64(mb*1e6), p.ReadBytes+int64(mb*1e6)
			p.AtOnce, p.ReadMS = n, p.ReadMS+int64(n)*4*3000 // each disk with four reads at once
			j.Progress = &p
			j.paceFeed(&p)
			if h.left[j] == 0 {
				j.State, j.Progress = "synced", nil
			}
		}
		if t%(15*time.Second) == 0 {
			h.m.paceTick()
			h.m.queueTick()
			h.m.diskTick()
		}
	}
}

// A copy of several disks has its host for itself. Another machine comes, and the manager
// has to find out whether the host takes two copies at once: it compares copies of one
// disk each. The host's ceiling holds for the disks of both.
func TestDisksAtOnceDoNotMisleadTheManager(t *testing.T) {
	for _, c := range []struct {
		name      string
		each, all float64
		deaf      bool
		limit     int
	}{
		{"each disk has a ceiling of its own", 100, 1e9, false, 2},
		{"the host gives no more to two", 100, 110, false, 1},
	} {
		h := &diskHost{paceWorld: newPaceWorld(t), key: "vmware/esx1", each: c.each, all: c.all, left: map[*Job]float64{}}
		h.m.mu.Lock()
		a, b := h.withDisks("a", "esx1", 5), h.withDisks("b", "esx1", 5)
		h.left[a], h.left[b] = 1e6, 1e6
		h.start(a)
		h.run(3*time.Minute, false)
		if n := a.Progress.AtOnce; (n == 4) != (c.each*4 < c.all) {
			t.Errorf("%s: alone it reads %d disks at once", c.name, n)
		}
		if hp := h.m.pace[h.key]; hp.last != nil && a.Progress.AtOnce > 1 {
			t.Errorf("%s: a copy of several disks was measured as one of one disk: %+v", c.name, hp.last)
		}
		h.start(b)
		h.run(6*time.Minute, false)
		if n := h.m.paceLimit(h.key); n != c.limit {
			t.Errorf("%s: the host takes %d copies at once, want %d: %+v\n%s", c.name, n, c.limit, h.m.pace[h.key].note, logOf(b))
		}
		h.run(20*time.Minute, false)
		if h.most > paceCeiling {
			t.Errorf("%s: %d disks were read at once from a host that takes %d copies at the most", c.name, h.most, paceCeiling)
		}
		if x, y := a.Progress.AtOnce, b.Progress.AtOnce; c.limit == 2 && (x != 2 || y != 2) {
			t.Errorf("%s: %d and %d disks at once in the end", c.name, x, y)
		}
		h.m.mu.Unlock()
	}
}

// A copy that reads several disks all the same, during a try, ends it without a result.
func TestATryBesideSeveralDisksHasNoResult(t *testing.T) {
	h := &diskHost{paceWorld: newPaceWorld(t), key: "vmware/esx1", each: 100, all: 1e9, left: map[*Job]float64{}}
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	a, b := h.withDisks("a", "esx1", 5), h.withDisks("b", "esx1", 5)
	h.left[a], h.left[b] = 1e6, 1e6
	h.start(a)
	h.measure(h.key, 100, 20)
	h.start(b)
	if h.m.pace[h.key].probe == nil {
		t.Fatal("it was not tried")
	}
	h.run(7*time.Minute, true)
	if hp := h.m.pace[h.key]; hp.probe != nil || hp.note != nil || h.m.paceLimit(h.key) != 1 {
		t.Fatalf("after seven minutes: %+v", hp)
	}
}

// The number goes with the answer to the reports of the copy that runs.
func TestTheAnswerToAReportSaysHowManyDisks(t *testing.T) {
	w := newPaceWorld(t)
	w.m.mu.Lock()
	a := w.withDisks("a", "esx1", 5)
	w.m.Nodes[a.SourceNode].Secret = "s"
	w.start(a)
	w.disks(a)
	pass := a.PassNo
	w.m.mu.Unlock()
	for _, c := range []struct {
		body string
		want int
	}{
		{fmt.Sprintf(`{"job":"a","pass":%d,"progress":{"phase":"syncing","disks":5,"total_size":9,"total_done":1}}`, pass), 4},
		{fmt.Sprintf(`{"job":"a","pass":%d,"progress":{"phase":"syncing"}}`, pass-1), 0},
		{fmt.Sprintf(`{"job":"a","pass":%d,"log":"a line"}`, pass), 0},
	} {
		r, rec := httptest.NewRequest("POST", "/api/node/report", strings.NewReader(c.body)), httptest.NewRecorder()
		r.Header.Set("X-Hcimig-Node", a.SourceNode+":s")
		w.m.hReport(rec, r)
		var got ReportAnswer
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 || !got.OK || got.DisksAtOnce != c.want {
			t.Errorf("%s: %d %s, want %d", c.body, rec.Code, rec.Body, c.want)
		}
	}
}

// Four disks at once, one of them much larger: the time left is that of the largest, also
// while the copy tries one disk fewer for a moment, and after the others are through.
func TestTimeLeftIsThatOfTheLongestDisk(t *testing.T) {
	const gb, speed = int64(1e9), 0.1 // GB/s of each disk
	left := []float64{3000, 100, 200, 300}
	j := &Job{ID: "j", State: "syncing", PassNo: 1}
	now := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	start, done := now, 0.0
	for i := 0; left[0] > 0; i++ {
		most, all, atOnce := 0.0, 0.0, 0
		for d := range left {
			if left[d] > most {
				most = left[d]
			}
			if all += left[d]; left[d] > 0 {
				atOnce++
			}
		}
		few := i%60 < 3 && atOnce > 1 // nine seconds in three minutes
		if few {
			atOnce--
		}
		p := &transfer.Progress{Phase: "syncing", Disks: 4, TotalSize: 3600 * gb, TotalDone: int64(done * float64(gb)), AtOnce: atOnce, Longest: int64(most * float64(gb))}
		j.paceFeed(p)
		j.Progress = p
		j.leftSeen(p, 1, now)
		got, want := float64(j.leftS(now)), left[0]/speed
		if now.Sub(start) >= leftFirst && (got < want*0.95-60 || got > want*1.1+900) {
			t.Fatalf("after %s: %.0f min said, %.0f min true", now.Sub(start), got/60, want/60)
		}
		now = now.Add(3 * time.Second)
		skip := few
		for d := len(left) - 1; d >= 0; d-- {
			if left[d] <= 0 {
				continue
			}
			if skip { // this one stands still
				skip = false
				continue
			}
			n := 3 * speed
			if n > left[d] {
				n = left[d]
			}
			left[d], done = left[d]-n, done+n
		}
	}
}

// What a copy says of itself with several disks: the counts since a disk is the one named,
// and what was compared of all of them.
func TestPaceFeedOfSeveralDisks(t *testing.T) {
	j := &Job{paceDisk: -1}
	for _, p := range []transfer.Progress{
		{Disk: 0, TotalDone: 100, ReadBytes: 100, ReadMS: 10, WaitMS: 4, SendMS: 2},
		{Disk: 0, TotalDone: 400, ReadBytes: 400, ReadMS: 40, WaitMS: 8, SendMS: 4, AtOnce: 3},
		{Disk: 2, TotalDone: 700, ReadBytes: 300, ReadMS: 30, WaitMS: 1, SendMS: 1, AtOnce: 2},
		{Disk: 1, TotalDone: 800, ReadBytes: 100, ReadMS: 10, WaitMS: 1, SendMS: 1, AtOnce: 1},
		{Disk: 1, TotalDone: 500, ReadBytes: 150, ReadMS: 15, WaitMS: 2, SendMS: 2, AtOnce: 1}, // compared once more
		{Disk: 1, TotalDone: 600, ReadBytes: 250, ReadMS: 25, WaitMS: 3, SendMS: 3, AtOnce: 1},
	} {
		p := p
		j.paceFeed(&p)
	}
	if j.paceScan != 900 || j.paceBytes != 950 || j.paceMS != 95 || j.paceDestMS != 12+2+6 || j.paceSiteMS != 4+1+3 {
		t.Fatalf("compared %d, read %d in %d ms, waited %d ms, sent for %d ms", j.paceScan, j.paceBytes, j.paceMS, j.paceDestMS, j.paceSiteMS)
	}
}

// Disks are not copied in the order of their numbers: that a disk of a lower number is
// named now does not say that nothing moved.
func TestDataMovesInWhateverOrderTheDisksCome(t *testing.T) {
	at := transfer.Progress{Disk: 3, TotalDone: 500, SentBytes: 50, WireBytes: 5, ReadBytes: 40, Scanned: 40}
	for _, c := range []struct {
		name string
		p    transfer.Progress
		want bool
	}{
		{"the same again", at, false},
		{"a disk of a lower number", transfer.Progress{Disk: 1, TotalDone: 600, SentBytes: 50, WireBytes: 5, ReadBytes: 10, Scanned: 10}, true},
		{"it began again", transfer.Progress{Disk: 0, TotalDone: 10, ReadBytes: 90, Scanned: 90}, false},
		{"it reads", transfer.Progress{Disk: 3, TotalDone: 500, SentBytes: 50, WireBytes: 5, ReadBytes: 41, Scanned: 40}, true},
	} {
		if got := dataMoved(&at, &c.p); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
