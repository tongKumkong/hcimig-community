package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// flowWorld: machines without a host of their own that go to one datastore.
type flowWorld struct {
	*paceWorld
	key string
	js  []*Job
}

func newFlowWorld(t *testing.T, n int) *flowWorld {
	w := &flowWorld{paceWorld: newPaceWorld(t)}
	w.m.mu.Lock()
	t.Cleanup(w.m.mu.Unlock)
	for i := 0; i < n; i++ {
		w.js = append(w.js, w.job(fmt.Sprintf("j%02d", i), ""))
	}
	w.key = w.m.storeKey(w.js[0])
	return w
}

func (w *flowWorld) running() (n int) {
	for _, j := range w.js {
		if running(j) {
			n++
		}
	}
	return n
}

// run lets the copies work for d: each second read ms of its work at the source and dest
// ms waiting for the new VM, at mbps. The line is looked at every three seconds.
func (w *flowWorld) run(d time.Duration, read, dest, mbps int64) {
	for t := time.Duration(0); t < d; t += 3 * time.Second {
		w.now = w.now.Add(3 * time.Second)
		for _, j := range w.js {
			if !running(j) {
				continue
			}
			p := transfer.Progress{Phase: "syncing", TotalSize: 1 << 50}
			if j.Progress != nil {
				p = *j.Progress
			}
			p.Scanned += 3 * mbps << 20
			p.TotalDone, p.ReadBytes = p.Scanned, p.Scanned
			p.ReadMS, p.WaitMS = p.ReadMS+3*read, p.WaitMS+3*dest
			j.Progress = &p
			j.paceFeed(&p)
		}
		w.m.paceTick()
		w.m.queueTick()
	}
}

func (w *flowWorld) order(js ...*Job) {
	w.t.Helper()
	for _, j := range js {
		w.start(j)
	}
}

// The lab, 2026-12-25: copies that wait for their sources only leave room for others.
func TestADatastoreNobodyWaitsForTakesMore(t *testing.T) {
	w := newFlowWorld(t, 12)
	w.order(w.js...)
	if n := w.running(); n != storeStart {
		t.Fatalf("%d copies started, not %d", n, storeStart)
	}
	w.run(20*time.Second, 7000, 1, 10)
	if n := w.running(); n != storeStart {
		t.Fatalf("%d copies run before anything was seen", n)
	}
	last := w.running()
	for i := 0; i < 60 && w.running() < 12; i++ {
		w.run(9*time.Second, 7000, 1, 10)
		if n := w.running(); n > last+1 {
			t.Fatalf("%d copies of whole disks started at once", n-last)
		} else {
			last = n
		}
	}
	if n := w.running(); n != 12 {
		t.Fatalf("only %d of 12 run although nobody waits for the datastore", n)
	}
	if hp := w.m.pace[w.key]; hp.Limit > storeStart && hp.extra == 0 {
		t.Fatalf("found by trying: %d", hp.Limit)
	}
}

// Copies that wait for the datastore half of their time: what came on top goes again,
// and none is paused for it.
func TestADatastoreThatIsWaitedForTakesNoMore(t *testing.T) {
	w := newFlowWorld(t, 16)
	w.order(w.js...)
	for i := 0; i < 40 && w.running() < 7; i++ {
		w.run(9*time.Second, 7000, 1, 10)
	}
	hp := w.m.pace[w.key]
	n := w.running()
	if n < 7 || hp.extra == 0 {
		t.Fatalf("%d run, %d on top", n, hp.extra)
	}
	w.run(2*flowWindow, 3000, 3100, 10)
	if hp.extra != 0 || w.m.gateLimit(w.key) >= n {
		t.Fatalf("still %d on top, %d at once", hp.extra, w.m.gateLimit(w.key))
	}
	now := w.running()
	if now < n {
		t.Fatalf("%d of %d copies were stopped", n-now, n)
	}
	// Between the two marks nothing changes.
	w.run(4*flowWindow, 7000, 3000, 10)
	if hp.extra != 0 {
		t.Fatalf("%d on top of a datastore that is waited for", hp.extra)
	}
	for _, j := range w.js[:3] {
		j.State = "ready" // these are through
	}
	w.run(9*time.Second, 7000, 3000, 10)
	if w.running() > now-3 && w.running() > w.m.paceLimit(w.key) {
		t.Fatalf("%d run, new ones were to wait until %d", w.running(), w.m.paceLimit(w.key))
	}
}

// Short copies that come and go: no set of them ever stands still for a measurement.
func TestShortCopiesOfAFleetAreNotHeldToFour(t *testing.T) {
	w := newFlowWorld(t, 60)
	for _, j := range w.js {
		j.Memo = &transfer.PassMemo{Tokens: []string{"t"}, Changes: []string{"c"}}
	}
	w.order(w.js...)
	began, most := map[*Job]time.Time{}, 0
	for i := 0; i < 400; i++ {
		w.run(3*time.Second, 300, 60, 2)
		for _, j := range w.js {
			switch {
			case !running(j):
				delete(began, j)
			case began[j].IsZero():
				began[j] = w.now
			case w.now.Sub(began[j]) >= 21*time.Second:
				j.State, j.Progress = "synced", nil // through, and due again at once
				j.Memo = &transfer.PassMemo{Tokens: []string{"t"}, Changes: []string{"c"}}
				delete(began, j)
				w.start(j)
			}
		}
		if n := w.running(); n > most {
			most = n
		}
	}
	if most != storeCeil {
		t.Fatalf("at most %d of them ran at once, not %d", most, storeCeil)
	}

	// A wave of first copies does not take these places all at once.
	for _, j := range w.js {
		j.State, j.QueuedAt, j.Progress = "ready", nil, nil
	}
	w.now = w.now.Add(time.Second)
	wave := w.js[:20]
	for _, j := range wave {
		j.Memo = nil
	}
	w.order(wave...)
	if n := w.running(); n > w.m.paceLimit(w.key)+1 {
		t.Fatalf("%d first copies started at once", n)
	}
	if d := wave[19].Detail; !strings.Contains(d, "waits its turn") && wave[19].QueuedAt == nil {
		t.Fatalf("the last one: %q", d)
	}
	before := w.running()
	w.run(30*time.Second, 7000, 1, 10)
	if n := w.running(); n > before {
		t.Fatalf("%d more started before the last one was seen at work", n-before)
	}
	w.run(3*flowWindow, 7000, 1, 10)
	if n := w.running(); n <= before {
		t.Fatal("no further one starts although the datastore has room")
	}
}

// "Slower" from next to nothing to a little more is no reason to take one fewer.
func TestSlowerCountsOnlyWhereItIsWaitedFor(t *testing.T) {
	for _, c := range []struct {
		dest  int64
		fewer bool
	}{{50, false}, {4000, true}} {
		w := newFlowWorld(t, storeStart+2)
		hp := w.m.paceOf(w.key)
		hp.Limit = storeStart + 2 // found by trying
		w.order(w.js...)
		w.run(3*time.Minute, 7000, c.dest/10, 10)
		if hp.kept == nil {
			t.Fatal("not measured")
		}
		w.run(8*time.Minute, 7000, c.dest, 10)
		if got := hp.Limit < storeStart+2; got != c.fewer {
			t.Fatalf("%d ms of 7000 waited: takes %d at once", c.dest, hp.Limit)
		}
		hp.Limit, hp.kept, hp.slow = storeStart, nil, 0
		for _, j := range w.js[storeStart:] {
			j.State = "synced"
		}
		w.run(3*time.Minute, 7000, c.dest, 10)
		w.run(8*time.Minute, 7000, 10*c.dest, 10)
		if hp.Limit != storeStart {
			t.Fatalf("it takes %d, less than the number it begins with", hp.Limit)
		}
	}
}

// What stands still, or does not say how its time went, is no sign of room.
func TestNoRoomIsReadIntoSilence(t *testing.T) {
	w := newFlowWorld(t, 8)
	w.order(w.js...)
	w.run(30*time.Second, 7000, 1, 10)
	w.run(5*time.Minute, 0, 0, 0) // no write comes back
	if hp := w.m.pace[w.key]; hp.extra != 0 || hp.gateIdle(w.now) {
		t.Fatalf("they stand still: %d on top, waited for %.2f", hp.extra, hp.share)
	}
	w = newFlowWorld(t, 8)
	w.order(w.js...)
	w.run(5*time.Minute, 0, 0, 10) // an older reader
	if hp := w.m.pace[w.key]; hp.extra != 0 || w.running() != storeStart {
		t.Fatalf("they say nothing of their time: %d on top, %d run", hp.extra, w.running())
	}
}

// What is read at another site waits for the link when it sends: that says nothing of
// the datastore, and everything of the link.
func TestALinkIsNotTheDatastore(t *testing.T) {
	w := newFlowWorld(t, 8)
	for _, j := range w.js {
		w.m.Nodes[j.SourceNode].Via = "branch"
		j.paceVia = true
	}
	w.order(w.js...)
	for i := 0; i < 60; i++ {
		w.now = w.now.Add(3 * time.Second)
		for _, j := range w.js {
			if running(j) {
				p := transfer.Progress{Phase: "syncing", TotalSize: 1 << 50}
				if j.Progress != nil {
					p = *j.Progress
				}
				p.Scanned += 30 << 20
				p.TotalDone, p.ReadMS, p.SendMS, p.WaitMS = p.Scanned, p.ReadMS+600, p.SendMS+2400, p.WaitMS+10
				j.Progress = &p
				j.paceFeed(&p)
			}
		}
		w.m.paceTick()
		w.m.queueTick()
	}
	store, site := w.m.pace[w.key], w.m.pace["@site:branch"]
	if store == nil || site == nil || !store.gateIdle(w.now) || site.gateIdle(w.now) || site.extra != 0 {
		t.Fatalf("datastore %+v, link %+v", store, site)
	}
}
