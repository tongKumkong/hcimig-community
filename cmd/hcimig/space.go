package main

// The look at the source datastore's free space while a copy holds a
// snapshot or checkpoint (internal/spaceguard). A source whose open leaves
// something growing on the platform's storage sets passSource.space; this
// file asks it at intervals for as long as the copy reads, and ends the
// copy before the storage runs out: the data connection's sender is told
// (transfer.SendOptions.Watch), the copy returns, and runPass releases the
// source the way it does at any end, which removes the snapshot.

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/spaceguard"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// spaceWatch is the watch of one pass.
type spaceWatch struct {
	lt    *trace.Logger
	read  func() ([]spaceguard.Store, error)
	guard *spaceguard.Guard
	final bool
	word  string // "snapshot" or "checkpoint"

	gmu   sync.Mutex // guard
	armed int32
	stop  chan struct{}
	once  sync.Once
	low   atomic.Value // *spaceguard.LowError

	// What the copy still needs, from its progress.
	mu          sync.Mutex
	first       time.Time
	done, total int64
}

// spaceFirstLook: the first look after the snapshot was taken. The look
// before it is minutes old at most; this one gives the fall rate its
// second point.
var spaceFirstLook = time.Minute

// spaceWatches counts the watches that run. Only a test waits for them,
// before it puts the times above back.
var spaceWatches sync.WaitGroup

// startSpaceWatch begins the watch of a pass whose source said how to read
// its stores. before: what the look before the snapshot found.
func startSpaceWatch(lt *trace.Logger, src *passSource, final bool) *spaceWatch {
	if src.space == nil {
		return nil
	}
	w := &spaceWatch{lt: lt, read: src.space, guard: spaceguard.NewGuard(src.spaceCfg, src.name), final: final, word: src.spaceWord,
		armed: 1, stop: make(chan struct{})}
	if len(src.spaceBefore) > 0 {
		w.guard.Look(time.Now(), src.spaceBefore, 0, 0) // cannot refuse: the open just accepted these numbers
	}
	spaceWatches.Add(1)
	go func() {
		defer spaceWatches.Done()
		w.run()
	}()
	return w
}

func (w *spaceWatch) run() {
	next := spaceFirstLook
	failed := 0
	for {
		select {
		case <-w.stop:
			return
		case <-time.After(next):
		}
		if atomic.LoadInt32(&w.armed) == 0 {
			return
		}
		t0 := time.Now()
		stores, err := w.read()
		took := time.Since(t0)
		if err != nil {
			// Not being able to look is not a reason to end a copy: said
			// once, then looked again, more and more rarely.
			failed++
			if failed == 1 {
				w.lt.Event(trace.Warn, "source.space", fmt.Sprintf("the free space of the source's storage could not be read (%v): the copy goes on, and it is looked at again", err), trace.F{"error": err.Error()})
			}
			next = spaceguard.Interval * time.Duration(failed)
			if next > spaceguard.MaxInterval {
				next = spaceguard.MaxInterval
			}
			continue
		}
		if stores == nil {
			return // nothing is held any more
		}
		if failed > 0 {
			failed = 0
			w.lt.Event(trace.Info, "source.space", "the free space of the source's storage can be read again", nil)
		}
		left := w.timeLeft()
		w.gmu.Lock()
		low, nx := w.guard.Look(time.Now(), stores, left, took)
		w.gmu.Unlock()
		next = nx
		if low == nil {
			continue
		}
		if atomic.LoadInt32(&w.armed) == 0 {
			return // released meanwhile: nothing left to give up
		}
		low.Final, low.SnapWord = w.final, w.word
		w.low.Store(low)
		// The step that failed, with the numbers, in the job's record.
		w.lt.Step("source.space", spaceFields(low)).End(low)
		return
	}
}

func spaceFields(low *spaceguard.LowError) trace.F {
	f := trace.F{"when": low.When, "store": low.Store.Name, "free": low.Store.Free, "capacity": low.Store.Capacity, "floor": low.Floor, "rule": low.Rule}
	if low.Store.Kind != "" {
		f["kind"] = low.Store.Kind // "volume": a Hyper-V host's; none: a datastore
	}
	if low.Need > 0 {
		f["expected_growth"] = low.Need
	}
	if low.When == spaceguard.Merge {
		f["merge_can_need"], f["copy_needs_s"] = low.Store.Merge, int64(low.Left.Seconds())
	}
	if low.When == spaceguard.Forecast {
		f["lost_per_min"], f["floor_in_s"], f["copy_needs_s"] = low.PerMin, int64(low.In.Seconds()), int64(low.Left.Seconds())
	}
	if low.Store.Stale {
		f["numbers_may_be_old"] = true
	}
	return f
}

// err is what the sender is told (transfer.SendOptions.Watch): the refusal
// once there is one, for as long as the source is still held.
func (w *spaceWatch) err() error {
	if w == nil || atomic.LoadInt32(&w.armed) == 0 {
		return nil
	}
	if low, _ := w.low.Load().(*spaceguard.LowError); low != nil {
		return low
	}
	return nil
}

// tripped is the refusal, also after the source was released because of it.
func (w *spaceWatch) tripped() *spaceguard.LowError {
	if w == nil {
		return nil
	}
	low, _ := w.low.Load().(*spaceguard.LowError)
	return low
}

// disarm ends the watch: the source is released, or is about to be (a
// final copy whose data is stored: from there on nothing ends the pass).
func (w *spaceWatch) disarm() {
	if w == nil {
		return
	}
	atomic.StoreInt32(&w.armed, 0)
	w.once.Do(func() { close(w.stop) })
}

// progress takes the pass's progress, for what the copy still needs.
func (w *spaceWatch) progress(p transfer.Progress) {
	if w == nil || p.Phase != "syncing" {
		return
	}
	w.mu.Lock()
	if w.first.IsZero() || p.TotalDone < w.done {
		w.first = time.Now()
	}
	w.done, w.total = p.TotalDone, p.TotalSize
	w.mu.Unlock()
}

// timeLeft: what the copy still needs at its average speed so far; 0 when
// that cannot be said yet.
func (w *spaceWatch) timeLeft() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.first.IsZero() || w.done <= 0 || w.total <= w.done {
		return 0
	}
	el := time.Since(w.first)
	if el < 30*time.Second {
		return 0
	}
	return time.Duration(float64(w.total-w.done) / float64(w.done) * float64(el))
}

// closing writes the one line a pass leaves about its looks.
func (w *spaceWatch) closing() {
	if w == nil || w.tripped() != nil {
		return
	}
	w.gmu.Lock()
	defer w.gmu.Unlock()
	if s := w.guard.Summary(); s != "" && w.guard.Looks > 1 {
		w.lt.Event(trace.Info, "source.space", s, trace.F{"looks": w.guard.Looks, "store": w.guard.Lowest.Name, "free": w.guard.Lowest.Free,
			"capacity": w.guard.Lowest.Capacity, "room_above_floor": w.guard.LowestRoom})
	}
}

// asSpaceLow: err is (or wraps) a refusal of the space guard.
func asSpaceLow(err error) *spaceguard.LowError {
	var low *spaceguard.LowError
	if errors.As(err, &low) {
		return low
	}
	return nil
}

// spaceDefault is the floor of a reader nobody gave one: the defaults, or
// what --source-free-pct / --source-free-gib said.
func (a *agentFlags) spaceDefault() spaceguard.Config {
	return spaceguard.Config{SharePct: a.spacePct, AmountGiB: a.spaceGiB}
}
