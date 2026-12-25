package vmware

// What the VM itself feels of a copy.
//
// For as long as a copy reads, a running VM writes into its snapshot's files,
// and its disks carry the copy's reads as well. Both can make its own programs
// wait, and how fast the copy goes tells nothing of it. vSphere measures it: how
// long the VM's writes and reads take, every 20 seconds, kept for an hour. So
// what was usual before the copy is known when it begins, and the VM is
// compared with itself: no limit comes from somebody else's storage.
//
// When the VM waits clearly longer than before, the copy asks for a quarter as
// much. That is a trial. When the wait gets shorter, the copy stays with less
// and tries more again later, step by step. When it does not, the wait comes
// from the snapshot itself (on VMFS a write into it costs several) or from the
// VM's own work, and a slow copy would only keep the snapshot longer: it goes
// on at full speed and says so.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	waitBefore = 90 // samples of 20 s before the snapshot: half an hour
	waitWindow = 3  // samples for one look
	waitLeast  = 1  // operations a second, or nobody waits

	easeHold     = 10  // looks between two trials
	easeHoldMost = 60  // the same after several that changed nothing
	easeHelped   = 0.7 // the wait beyond the usual one, against before: reading less helped
	easeFelt     = 1.3 // the same: reading more is felt
	easeRestMost = 5 * time.Second
)

// waitEvery: between two looks (a variable for the tests).
var waitEvery = time.Minute

// easeRests: how long the copy leaves the disks alone after each read, in the
// times that one takes: full speed, half of it, a quarter.
var easeRests = []float64{0, 1, 3}

// vmWait is how long the VM's writes (0) and its reads (1) take, in
// milliseconds; -1: there were too few to say.
type vmWait [2]float64

// waitCounters: of vSphere's group virtualDisk, how long such an operation
// took and how many there were a second.
var waitCounters = [2][2]string{{"totalWriteLatency", "numberWriteAveraged"}, {"totalReadLatency", "numberReadAveraged"}}

// waitIDs finds the server's numbers of the counters. They stay the same for
// as long as the server lives, and the list is long: asked once.
func (c *Client) waitIDs(ctx context.Context) (ids [2][2]string, err error) {
	if v, ok := c.waitIDsOf.Load().([2][2]string); ok {
		return v, nil
	}
	if c.sc.PerfManager.Value == "" {
		return ids, errors.New("this server offers no performance counters")
	}
	p, err := c.props(ctx, c.sc.PerfManager, "perfCounter")
	if err != nil {
		return ids, err
	}
	for _, n := range p["perfCounter"].children("PerfCounterInfo") {
		if n.str("groupInfo", "key") != "virtualDisk" || n.str("rollupType") != "average" {
			continue
		}
		for k := range waitCounters {
			for i, name := range waitCounters[k] {
				if n.str("nameInfo", "key") == name {
					ids[k][i] = n.str("key")
				}
			}
		}
	}
	for k := range ids {
		if ids[k][0] == "" || ids[k][1] == "" {
			return ids, errors.New("this server does not count how long a VM's disks take")
		}
	}
	c.waitIDsOf.Store(ids)
	return ids, nil
}

// waits reads the newest samples of a VM, the oldest first, over all its disks.
func (c *Client) waits(ctx context.Context, vm moRef, samples int) ([]vmWait, error) {
	ids, err := c.waitIDs(ctx)
	if err != nil {
		return nil, err
	}
	q := vm.xml("entity") + tag("maxSample", strconv.Itoa(samples))
	for k := range ids {
		for _, id := range ids[k] {
			q += "<metricId>" + tag("counterId", id) + tag("instance", "*") + "</metricId>"
		}
	}
	r, err := c.call(ctx, "QueryPerf", c.sc.PerfManager.xml("_this")+"<querySpec>"+q+tag("intervalId", "20")+tag("format", "normal")+"</querySpec>")
	if err != nil {
		return nil, err
	}
	rv := r.child("returnval")
	series := map[string][]*node{} // counter and disk
	var disks []string
	for _, s := range rv.children("value") {
		id, disk := s.str("id", "counterId"), s.str("id", "instance")
		series[id+" "+disk] = s.children("value")
		if id == ids[0][1] {
			disks = append(disks, disk)
		}
	}
	out := make([]vmWait, len(rv.children("sampleInfo")))
	for i := range out {
		for k := range ids {
			ops, ms := 0.0, 0.0
			for _, disk := range disks {
				took, n := series[ids[k][0]+" "+disk], series[ids[k][1]+" "+disk]
				if i >= len(took) || i >= len(n) || n[i].int64() <= 0 || took[i].int64() < 0 {
					continue // -1: vSphere has no value
				}
				ops += float64(n[i].int64())
				ms += float64(n[i].int64()) * float64(took[i].int64())
			}
			out[i][k] = -1
			if ops >= waitLeast {
				out[i][k] = ms / ops
			}
		}
	}
	return out, nil
}

// usualWait is the middle one of each kind; -1 with fewer than least of them.
func usualWait(l []vmWait, least int) (w vmWait) {
	for k := range w {
		var v []float64
		for _, x := range l {
			if x[k] >= 0 {
				v = append(v, x[k])
			}
		}
		w[k] = -1
		if len(v) >= least {
			sort.Float64s(v)
			w[k] = v[len(v)/2]
		}
	}
	return w
}

// easing decides from one look to the next how much the copy asks for. It
// knows no clock and no server.
type easing struct {
	usual vmWait  // before the copy
	step  int     // into easeRests
	try   int     // -1: less is asked for on trial; 1: more
	was   float64 // how much too long the VM waited before that
	skip  int     // looks to pass over: they hold time from before the change
	hold  int     // looks until the next trial
	fails int     // trials in a row that were taken back
	slow  bool    // the last look was clearly worse
	sure  bool    // the trial's last look said that the copy stays slow
}

// over: how many ms the VM waits beyond what counts as usual, for the kind
// that is worse; 0: it does not.
func (e *easing) over(w vmWait) (ms float64, kind int) {
	for k := range w {
		if e.usual[k] < 0 || w[k] < 0 {
			continue
		}
		room := e.usual[k] // twice the usual, but 2 ms at the least and 10 at the most
		if room < 2 {
			room = 2
		} else if room > 10 {
			room = 10
		}
		if o := w[k] - e.usual[k] - room; o > ms {
			ms, kind = o, k
		}
	}
	return ms, kind
}

func (e *easing) to(step int) { e.step, e.skip = step, 1 }

// back: a trial was taken back; the next one waits, longer each time.
func (e *easing) back() {
	e.hold = easeHold << uint(e.fails)
	if e.hold >= easeHoldMost {
		e.hold = easeHoldMost
	} else {
		e.fails++
	}
}

// look takes the wait since the last look. what happened: "less": the copy
// asks for less on trial; "helped": and stays with it; "vain": it did not
// help; "full": the VM does not feel the full speed any more; "".
func (e *easing) look(w vmWait) (what string) {
	if e.skip > 0 {
		e.skip--
		return ""
	}
	over, _ := e.over(w)
	try := e.try
	// What keeps the copy slow takes two looks, as what slows it down does: the
	// VM's own work goes up and down, and one look may be chance. What lets it
	// go on takes one.
	if !e.sure && (try < 0 && over <= easeHelped*e.was || try > 0 && over > easeFelt*e.was) {
		e.sure = true
		return ""
	}
	e.try, e.sure = 0, false
	switch {
	case try < 0 && over > easeHelped*e.was:
		e.to(0)
		e.back()
		return "vain"
	case try < 0:
		e.fails, e.hold = 0, easeHold
		return "helped"
	case try > 0 && over > easeFelt*e.was:
		e.to(e.step + 1)
		e.back()
		return ""
	case try > 0:
		e.fails, e.hold = 0, easeHold
		if e.step == 0 {
			return "full"
		}
		return ""
	}
	if e.hold > 0 {
		e.hold--
		return ""
	}
	if e.step > 0 {
		e.try, e.was = 1, over
		e.to(e.step - 1)
		return ""
	}
	slow := e.slow
	e.slow = over > 0 && !slow
	if over == 0 || !slow {
		return "" // once may be chance
	}
	e.try, e.was = -1, over
	e.to(len(easeRests) - 1)
	return "less"
}

// watchWait looks at the VM once a minute (every) until the session ends.
func (s *Session) watchWait(done <-chan struct{}, every time.Duration, felt func(warn bool, msg string, f map[string]interface{})) {
	e := &easing{usual: s.usualWait, skip: 1} // the snapshot itself stops the VM for a moment
	said := map[string]bool{}
	failed := 0
	for {
		select {
		case <-done:
			return
		case <-time.After(every):
		}
		ctx, cancel := stopCtx(context.Background(), done)
		tctx, tcancel := context.WithTimeout(ctx, 30*time.Second)
		l, err := s.c.waits(tctx, s.vm, waitWindow)
		tcancel()
		cancel()
		if stopped(done) {
			return
		}
		if err != nil {
			// The copy is not held back on what is not known.
			s.eased.Store(0)
			e.step, e.try, e.sure = 0, 0, false
			if failed++; failed == 5 {
				s.logf("vmware: how long the VM's disks take is not looked at any more: %v", err)
				return
			}
			continue
		}
		failed = 0
		w := usualWait(l, 2)
		s.waitMu.Lock()
		s.waited = append(s.waited, w)
		s.waitMu.Unlock()
		what := e.look(w)
		s.eased.Store(int32(e.step))
		if what == "" || said[what] {
			continue
		}
		said[what] = true
		_, k := e.over(w)
		now := waitText(k, w[k], e.usual[k])
		switch what {
		case "less":
			felt(false, now+": the copy reads a quarter as much for some minutes, to see whether that is the reason", waitFields(w, e.usual))
		case "helped":
			felt(false, "Reading less helped the VM: the copy goes on slower and tries more again from time to time", waitFields(w, e.usual))
		case "full":
			felt(false, "The VM does not feel the copy any more: it reads at full speed again", waitFields(w, e.usual))
		case "vain":
			felt(true, now+", and it changed nothing that the copy read less. It comes from the snapshot, which the VM writes into while the copy reads, or from the VM's own work. "+
				"The copy goes on at full speed, so that the snapshot is gone sooner. If the users of this VM notice it, pause the copy and let it go on at a quiet time", waitFields(w, e.usual))
		}
	}
}

func waitText(k int, now, usual float64) string {
	return fmt.Sprintf("The VM waits %s for a %s to its disks (%s before the copy)", waitMS(now), [2]string{"write", "read"}[k], waitMS(usual))
}

func waitMS(v float64) string {
	if v < 1 {
		return "less than 1 ms"
	}
	return fmt.Sprintf("%.0f ms", v)
}

func waitFields(w, usual vmWait) map[string]interface{} {
	f := map[string]interface{}{}
	for k, name := range [2]string{"write", "read"} {
		if w[k] >= 0 && usual[k] >= 0 {
			f[name+"_ms"], f[name+"_ms_before"] = float64(int64(w[k]*10))/10, float64(int64(usual[k]*10))/10
		}
	}
	return f
}

// Waited says how long the VM's own writes and reads took during the copy and
// before it; "" when that is not known.
func (s *Session) Waited() string {
	s.waitMu.Lock()
	w := usualWait(s.waited, 1)
	s.waitMu.Unlock()
	var l []string
	for k, name := range [2]string{"write", "read"} {
		if w[k] >= 0 && s.usualWait[k] >= 0 {
			l = append(l, fmt.Sprintf("a %s took %s (%s before the copy)", name, waitMS(w[k]), waitMS(s.usualWait[k])))
		}
	}
	if len(l) == 0 {
		return ""
	}
	return "during this copy, on the VM itself, " + strings.Join(l, " and ")
}

// rest is called before every read of the VM's disks: a copy that the VM feels
// leaves them alone for a part of the time.
func (s *Session) rest() {
	r := easeRests[s.eased.Load()]
	if r == 0 {
		return
	}
	d := time.Duration(r * float64(s.readTook.Load()))
	if d > easeRestMost {
		d = easeRestMost
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-s.done:
	}
}

// took keeps how long a read takes, on the average of the last ones.
func (s *Session) took(d time.Duration) {
	was := s.readTook.Load()
	if was == 0 {
		was = int64(d)
	}
	s.readTook.Store(was + (int64(d)-was)/8)
}
