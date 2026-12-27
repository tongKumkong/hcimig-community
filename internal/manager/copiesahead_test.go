package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// aheadWorld: machines with planned cutovers, that were copied once a day or are on their first
// copy. The clock is the test's; it keeps when copies began.
type aheadWorld struct {
	*paceWorld
	js     []*Job
	day    time.Duration          // a copy of what a machine writes in a day takes that long
	whole  map[*Job]time.Duration // the first copy of a machine takes that long in all ...
	left   map[*Job]time.Duration // ... and the copy that runs, or that first one, still this
	no     map[*Job]int           // the number of the last copy that was seen to begin
	begun  map[*Job][]time.Time   //
	most   int                    // at once
	age    time.Duration          // the oldest last copy at a planned time
	oldest string                 // whose that is
	late   int                    // copies that ran at a planned time: the cutover would have waited
}

func newAheadWorld(t *testing.T, day time.Duration) *aheadWorld {
	w := &aheadWorld{paceWorld: newPaceWorld(t), day: day, whole: map[*Job]time.Duration{}, left: map[*Job]time.Duration{}, no: map[*Job]int{}, begun: map[*Job][]time.Time{}}
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	w.now, w.m.Options.CopiesPerHost = time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC), 3
	return w
}

// copied: a machine of host with a first copy of six hours and two of what changed since. m.mu held.
func (w *aheadWorld) copied(id, host string, plan time.Time) *Job {
	j := w.job(id, host)
	j.State, j.PassNo, j.CutoverPlan = "synced", 3, &plan
	j.Memo = &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}, Sizes: []int64{1 << 30}, Changes: []string{"52 aa/7"}}
	j.Params = map[string]string{"change_record": RecordTrusted}
	for _, days := range []int{3, 2, 1} {
		p := Pass{OK: true, Start: w.now.AddDate(0, 0, -days), Seconds: w.day.Seconds(), Compared: 1 << 30, NotRead: 1 << 38}
		if days == 3 {
			p.Seconds, p.Compared, p.NotRead = 6*3600, 1<<38, 0
		}
		j.Passes = append(j.Passes, p)
	}
	w.js = append(w.js, j)
	return j
}

// first: a machine of host, of 1000 GiB, whose first copy takes that long in all. After a pause
// it goes on where it was. m.mu held.
func (w *aheadWorld) first(id, host string, plan time.Time, takes time.Duration) *Job {
	j := w.job(id, host)
	src := w.m.Nodes[j.SourceNode]
	src.Machine.Tracking, src.Knows = &inventory.Tracking{Short: true, How: "changed-block tracking"}, []string{KnowsGoOn}
	src.Machine.Disks = []inventory.Disk{{Name: "sda", Size: 1000 << 30}}
	j.Params, j.CutoverPlan = map[string]string{"change_record": RecordTrusted}, &plan
	w.whole[j], w.left[j] = takes, takes
	w.js = append(w.js, j)
	return j
}

// play lets the time go by until to, a minute at a time. A cutover is over at once. m.mu held.
func (w *aheadWorld) play(to time.Time) {
	m := w.m
	for ; w.now.Before(to); w.now = w.now.Add(time.Minute) {
		m.idx = nil
		for _, j := range w.js { // their schedule (schedulerTick goes by the real clock)
			if _, in := m.noCopies(j, w.now); !in && j.State == "synced" && !copyStands(j) && j.IntervalMin > 0 && !w.now.Before(j.NextSync) && m.copyTooLate(j, w.now) == nil {
				w.start(j)
			}
		}
		m.compareTick()
		m.hoursTick()
		m.queueTick()
		run := 0
		for _, j := range w.js {
			if j.CutoverPlan != nil && !w.now.Before(*j.CutoverPlan) {
				if last := lastCopy(j); last == nil {
					w.t.Errorf("%s has no copy at its planned time", j.ID)
				} else if age := w.now.Sub(last.Start); age > w.age {
					w.age, w.oldest = age, fmt.Sprintf("%s: %d copies, the last at %s, %s %q", j.ID, len(j.Passes), last.Start.Format("15:04"), j.State, j.Detail)
				}
				if j.State == "syncing" {
					w.late++
				}
				j.State, j.CutoverPlan = "done", nil
			}
			if j.State != "syncing" {
				continue
			}
			w.minute(j)
			if j.State == "syncing" {
				run++
			}
		}
		if run > w.most {
			w.most = run
		}
	}
}

// minute: what the running copy of j does in one.
func (w *aheadWorld) minute(j *Job) {
	m, p, first, whole := w.m, &j.Passes[len(j.Passes)-1], w.whole[j] > 0 && lastCopy(j) == nil, j.RecordLost != nil || j.RehashNext || j.NoMemo
	done := func() int64 { return int64(1000 * (1 - w.left[j].Hours()/w.whole[j].Hours())) }
	if w.no[j] != j.PassNo { // it begins
		w.no[j], w.begun[j], p.Start = j.PassNo, append(w.begun[j], w.now), w.now
		if whole {
			w.left[j] = compareTime(j)
		} else if !first {
			w.left[j] = time.Duration(float64(w.day) * float64(w.now.Sub(lastCopy(j).Start)) / float64(24*time.Hour))
		}
	} else if _, stands := m.heldNow(j, w.now); !stands {
		w.left[j] -= time.Minute
		if first {
			w.report(j, done(), 1000, 0.1)
			j.leftPass = j.PassNo
			j.leftAt = []leftSample{{at: w.now.Add(-time.Minute), done: j.Progress.TotalDone - int64(float64(1000<<30)/w.whole[j].Minutes())}, {at: w.now, done: j.Progress.TotalDone}}
		}
	}
	switch {
	case j.Stopping != nil:
		m.passStopped(j, true, "")
		if p.Seconds = w.now.Sub(p.Start).Seconds(); first {
			p.Compared = done() << 30
		}
	case w.left[j] <= 0:
		p.OK, p.Seconds, p.Compared, p.NotRead = true, w.now.Sub(p.Start).Seconds(), 1<<28, 1<<38
		if first || whole {
			p.Compared, p.NotRead, j.RecordLost, j.RehashNext = 1<<38, 0, nil, false
		}
		if j.State, j.Detail, j.AuditNext, j.Progress = "synced", "", false, nil; first {
			j.Memo = &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}, Sizes: []int64{1 << 30}, Changes: []string{"52 aa/7"}}
		}
		j.NextSync = w.now.Add(time.Duration(j.IntervalMin) * time.Minute)
	}
}

// The machines of a wave from one host are copied one after the other ahead of their cutover,
// and once more where that was long before it: not back to back until then, each time with a
// snapshot. The same beside a longer compare, and where their cutovers come one by one. Where
// the host takes one at once, none is left out for another's second copy.
func TestCopiesAheadOfAWaveAreNotRepeated(t *testing.T) {
	for _, c := range []struct {
		name  string
		n     int
		apart time.Duration
		long  bool
		takes int
		old   time.Duration
	}{
		{"at one time", 20, 0, false, 3, time.Hour},
		{"at one time, one at once", 28, 0, false, 1, 90 * time.Minute},
		{"ten minutes apart", 12, 10 * time.Minute, false, 3, time.Hour},
		{"beside a compare of six hours", 3, 0, true, 3, time.Hour},
	} {
		w := newAheadWorld(t, 10*time.Minute)
		func() {
			w.m.mu.Lock()
			defer w.m.mu.Unlock()
			w.m.Options.CopiesPerHost = c.takes
			at := w.now.Add(12 * time.Hour)
			for i := 0; i < c.n; i++ {
				w.copied(fmt.Sprintf("m%02d", i), "esx01", at)
				at = at.Add(c.apart)
			}
			if c.long {
				at = at.Add(10 * time.Minute)
				w.copied("long", "esx01", at).RecordLost = &RecordLost{At: w.now}
			}
			w.play(at.Add(time.Minute))
			for _, j := range w.js {
				if n := len(w.begun[j]); n < 1 || n > 5 {
					t.Errorf("%s: %s was copied %d times ahead of its cutover", c.name, j.ID, n)
				}
			}
			if w.age > c.old {
				t.Errorf("%s: at its planned time the last copy of a machine is %s old (%s)", c.name, w.age, w.oldest)
			}
		}()
	}
}

// They go before the first copies of other machines, and take turns among themselves: planned at
// an hour's notice, all of them were read from their host at once.
func TestCopiesAheadTakeTurns(t *testing.T) {
	w := newAheadWorld(t, 10*time.Minute)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := 0; i < 3; i++ { // the host is full
		w.start(w.job(fmt.Sprintf("new%d", i), "esx01"))
	}
	plan := w.now.Add(time.Hour)
	for i := 0; i < 12; i++ {
		w.copied(fmt.Sprintf("m%02d", i), "esx01", plan)
	}
	w.play(w.now.Add(time.Minute))
	run, wait := 0, 0
	for _, j := range w.js {
		if j.State == "syncing" {
			run++
		} else if strings.HasPrefix(j.Detail, "waits its turn: host esx01 takes 3 at once; place ") && strings.Contains(logOf(j), "began is copied when its turn comes, ") {
			wait++
		}
	}
	if run != 3 || wait != 7 { // the last two are not due yet
		t.Errorf("%d run and %d wait: %q", run, wait, w.js[0].Log)
	}
	w.play(plan)
	if w.most > 3 || m.Jobs["new0"].State != "syncing" {
		t.Errorf("%d at once; the first copy of another machine: %s", w.most, m.Jobs["new0"].State)
	}
	for _, j := range w.js {
		if len(w.begun[j]) != 1 || lastCopy(j).Start.Before(plan.Add(-time.Hour)) {
			t.Errorf("%s: %d copies, the last of %s", j.ID, len(w.begun[j]), lastCopy(j).Start)
		}
	}
}
