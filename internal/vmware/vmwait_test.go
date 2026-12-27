package vmware

import (
	"fmt"
	"math"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A copy steps back for a VM that waits longer because of it, and only then.
func TestACopyIsEasedOnlyWhenThatHelps(t *testing.T) {
	shares := []float64{1, 0.5, 0.25} // of the copy's reads, by step
	for _, tc := range []struct {
		name  string
		wait  func(look, step int) float64
		eased func(looks int, end int) bool // at less than full speed; the last step
		said  string
	}{
		{"a few ms", func(_, step int) float64 { return 2 + 5*shares[step] },
			func(n, _ int) bool { return n == 0 }, ""},
		{"half as much will do", func(_, step int) float64 { return 2 + 9*shares[step] },
			func(n, end int) bool { return n > 500 && end == 1 }, "less helped"},
		{"it will not", func(_, step int) float64 { return 2 + 60*shares[step] },
			func(n, end int) bool { return n > 500 && end == 2 }, "less helped"},
		{"it will not any more", func(look, step int) float64 {
			if look < 100 {
				return 2 + 9*shares[step]
			}
			return 2 + 60*shares[step]
		}, func(n, end int) bool { return n > 500 && end == 2 }, "less helped"},
		{"and then the VM's own work is the reason", func(look, step int) float64 {
			if look < 100 {
				return 2 + 9*shares[step]
			}
			return 40 + 9*shares[step]
		}, func(n, end int) bool { return n < 300 && end == 0 }, "less helped full vain"},
		{"it does not wait longer", func(int, int) float64 { return 3 },
			func(n, _ int) bool { return n == 0 }, ""},
		{"once, by chance", func(look, _ int) float64 {
			if look%7 == 0 {
				return 60
			}
			return 2
		}, func(n, _ int) bool { return n == 0 }, ""},
		{"the copy's reads are the reason", func(_, step int) float64 { return 2 + 20*shares[step] },
			func(n, end int) bool { return n > 500 && end > 0 }, "less helped"},
		{"half the reads do not disturb it", func(_, step int) float64 {
			if step == 0 {
				return 20
			}
			return 2
		}, func(n, end int) bool { return n > 500 && end > 0 }, "less helped"},
		// Reading slowly would only keep the snapshot longer.
		{"the snapshot is the reason", func(int, int) float64 { return 9 },
			func(n, end int) bool { return n > 0 && n < 60 && end == 0 }, "less vain"},
		{"the VM's own work, which ends", func(look, _ int) float64 {
			if look < 40 {
				return 30
			}
			return 2
		}, func(n, end int) bool { return n < 20 && end == 0 }, "less vain"},
		{"disturbed for a while only", func(look, step int) float64 {
			if look < 40 {
				return 2 + 20*shares[step]
			}
			return 2
		}, func(n, end int) bool { return n < 70 && end == 0 }, "less helped full"},
	} {
		e := &easing{usual: vmWait{2, -1}, skip: 1}
		n, said := 0, map[string]bool{}
		var words []string
		for look := 0; look < 600; look++ {
			if e.step > 0 {
				n++
			}
			if what := e.look(vmWait{tc.wait(look, e.step), 500}); what != "" && !said[what] {
				said[what] = true
				words = append(words, what)
			}
		}
		if got := strings.Join(words, " "); got != tc.said || !tc.eased(n, e.step) {
			t.Errorf("%s: %q, wanted %q; less was asked for in %d of 600 looks, at the end step %d", tc.name, got, tc.said, n, e.step)
		}
	}
	// Nothing to compare with, or nobody asks for anything: nothing is done.
	for _, e := range []*easing{{usual: vmWait{-1, -1}}, {usual: vmWait{2, 2}}} {
		w := vmWait{-1, -1}
		if e.usual[0] < 0 {
			w = vmWait{80, 80}
		}
		for i := 0; i < 50; i++ {
			if what := e.look(w); what != "" || e.step != 0 {
				t.Fatalf("usual %v, now %v: %q", e.usual, w, what)
			}
		}
	}
}

// The VM has more to do than in the half hour before the copy (a copy that runs
// into the working day), a minute more and a minute less, and does not feel the
// copy at all: the copy loses little time on trials that chance decides.
func TestAWaitThatGoesUpAndDownByItself(t *testing.T) {
	const looks, copies = 1440, 40
	speed := 0.0
	for i := int64(0); i < copies; i++ {
		r := rand.New(rand.NewSource(i))
		e := &easing{usual: vmWait{2, -1}, skip: 1}
		for look := 0; look < looks; look++ {
			speed += 1 / (1 + easeRests[e.step]) / looks / copies
			e.look(vmWait{8 * math.Exp(0.6*r.NormFloat64()), -1})
		}
	}
	if speed < 0.85 {
		t.Fatalf("the copy goes at %.0f%% of its speed", 100*speed)
	}
}

// waitingVM: a vCenter that measures the VM: ms per write and per read, by the
// number of samples asked for (90 before the snapshot, 3 while the copy reads).
func waitingVM(t *testing.T, ms func(samples int) (write, read int)) *fakeVC {
	f := newFake(t)
	f.webVM("vm-1", "poweredOn")
	f.perf = ms
	var b strings.Builder
	for i, n := range []string{"cpu usage", "virtualDisk totalReadLatency", "virtualDisk totalWriteLatency", "virtualDisk numberReadAveraged", "virtualDisk numberWriteAveraged", "datastore totalWriteLatency", "disk usage"} {
		p := strings.Fields(n)
		fmt.Fprintf(&b, "<PerfCounterInfo><key>%d</key><nameInfo><key>%s</key></nameInfo><groupInfo><key>%s</key></groupInfo><rollupType>average</rollupType></PerfCounterInfo>", 170+i, p[1], p[0])
	}
	f.objs["PerfMgr"] = fakeObj{typ: "PerformanceManager"}
	f.extra["PerfMgr"] = map[string]string{"perfCounter": val("ArrayOfPerfCounterInfo", b.String())}
	return f
}

// What the VM feels is measured before and during the copy, told, and goes
// into the record at the end.
func TestTheVMsOwnWaitIsMeasured(t *testing.T) {
	was := waitEvery
	waitEvery = time.Millisecond
	defer func() { waitEvery = was }()
	f := waitingVM(t, func(samples int) (int, int) {
		if samples == waitBefore {
			return 2, 5
		}
		return 9, 5
	})
	c := connect(t, f)
	var mu sync.Mutex
	var told []string
	vain := make(chan bool, 1)
	s, err := c.Open("vm-1", Options{Felt: func(warn bool, msg string, fields map[string]interface{}) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, fmt.Sprintf("%v %s %v", warn, msg, fields["write_ms_before"]))
		if warn {
			vain <- true
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-vain:
	case <-time.After(20 * time.Second):
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(told) != 2 || !strings.HasPrefix(told[0], "false The VM waits 9 ms for a write to its disks (2 ms before the copy)") || !strings.Contains(told[1], "true The VM waits 9 ms") {
		t.Fatalf("%q", told)
	}
	if w := s.Waited(); !strings.Contains(w, "a write took 9 ms (2 ms before the copy)") || !strings.Contains(w, "a read took 5 ms (5 ms before the copy)") {
		t.Fatalf("%q", w)
	}

	// The final copy of a cutover is waited for: nothing is measured.
	asked := f.count("QueryPerf")
	if s, err = c.Open("vm-1", Options{Final: true}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if err := s.Close(); err != nil || f.count("QueryPerf") != asked || s.Waited() != "" {
		t.Fatalf("%v, asked %d times, %q", err, f.count("QueryPerf")-asked, s.Waited())
	}
}

// A copy that is to give way to nobody does not give way to the VM either, from
// one moment to the next. What the VM feels goes into the record all the same.
func TestACopyThatGivesWayToNobody(t *testing.T) {
	was := waitEvery
	waitEvery = time.Millisecond
	defer func() { waitEvery = was }()
	f := waitingVM(t, func(samples int) (int, int) {
		if samples == waitBefore {
			return 2, 2
		}
		return 60, 2
	})
	c := connect(t, f)
	var full atomic.Bool
	full.Store(true)
	told := make(chan string, 100)
	s, err := c.Open("vm-1", Options{Full: full.Load, Felt: func(_ bool, msg string, _ map[string]interface{}) { told <- msg }})
	if err != nil {
		t.Fatal(err)
	}
	for asked, till := f.count("QueryPerf"), time.Now().Add(20*time.Second); f.count("QueryPerf") < asked+20 && time.Now().Before(till); {
		time.Sleep(time.Millisecond)
	}
	if n := s.easesBy(); n != 0 || len(told) != 0 {
		t.Errorf("at full speed: step %d, %d told", n, len(told))
	}
	full.Store(false)
	select {
	case msg := <-told:
		if !strings.Contains(msg, "the copy reads a quarter as much for some minutes") {
			t.Error(msg)
		}
	case <-time.After(20 * time.Second):
		t.Error("it does not give way again")
	}
	s.eased.Store(2)
	if full.Store(true); s.easesBy() != 0 {
		t.Error("it still gives way")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if w := s.Waited(); !strings.Contains(w, "a write took 60 ms (2 ms before the copy)") {
		t.Errorf("%q", w)
	}
}

// A copy that holds back rests before a read, for as long as one takes, and
// not beyond the end of the session.
func TestRestBeforeARead(t *testing.T) {
	s := &Session{done: make(chan struct{})}
	s.took(10 * time.Millisecond)
	t0 := time.Now()
	s.rest()
	if d := time.Since(t0); d > 9*time.Millisecond {
		t.Logf("at full speed: %v", d) // a busy computer; nothing was waited for
	}
	s.eased.Store(int32(len(easeRests) - 1))
	t0 = time.Now()
	if s.rest(); time.Since(t0) < 30*time.Millisecond {
		t.Fatalf("a quarter of the time: %v", time.Since(t0))
	}
	s.readTook.Store(int64(time.Hour))
	close(s.done)
	t0 = time.Now()
	if s.rest(); time.Since(t0) > easeRestMost/2 {
		t.Fatalf("after the end: %v", time.Since(t0))
	}
}
