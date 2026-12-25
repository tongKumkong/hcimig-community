package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/hyperv"
	"hcimig/internal/inventory"
	"hcimig/internal/spaceguard"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

const tGiB = int64(1) << 30

// spaceSource is a source read from a snapshot that grows on a datastore:
// free is what the datastore has now, readErr makes the look fail.
type spaceSource struct {
	img      string
	free     int64 // atomic, bytes
	readErr  int32 // atomic: 1 = the platform does not answer the look
	looks    int32
	held     int32
	cleanups int32
}

func (f *spaceSource) pass() *passSource {
	var ps *passSource
	ps = &passSource{name: "db01", spaceWord: "snapshot",
		inventory: func() (*inventory.Machine, error) { return &inventory.Machine{Hostname: "db01"}, nil },
		open: func(tl *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			d, err := transfer.OpenImage(f.img, 0)
			if err != nil {
				return nil, nil, nil, err
			}
			atomic.StoreInt32(&f.held, 1)
			store := func() spaceguard.Store {
				return spaceguard.Store{Name: "ds-prod-01", Capacity: 1000 * tGiB, Free: atomic.LoadInt64(&f.free)}
			}
			ps.spaceBefore = []spaceguard.Store{store()}
			ps.space = func() ([]spaceguard.Store, error) {
				atomic.AddInt32(&f.looks, 1)
				if atomic.LoadInt32(&f.held) == 0 {
					return nil, nil
				}
				if atomic.LoadInt32(&f.readErr) == 1 {
					return nil, errors.New("the server did not answer")
				}
				return []spaceguard.Store{store()}, nil
			}
			return &inventory.Machine{Hostname: "db01", Disks: []inventory.Disk{d.Info()}}, []transfer.SourceDisk{d}, func() error {
				atomic.StoreInt32(&f.held, 0)
				atomic.AddInt32(&f.cleanups, 1)
				return d.Close()
			}, nil
		}}
	return ps
}

// fastLooks makes the watch look every few milliseconds for a test.
func fastLooks(t *testing.T) {
	t.Helper()
	f, i, mi := spaceFirstLook, spaceguard.Interval, spaceguard.MinInterval
	spaceFirstLook, spaceguard.Interval, spaceguard.MinInterval = 20*time.Millisecond, 20*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() {
		spaceWatches.Wait()
		spaceFirstLook, spaceguard.Interval, spaceguard.MinInterval = f, i, mi
	})
}

type eventLog struct {
	mu sync.Mutex
	ev []trace.Event
}

func (l *eventLog) sink(e *trace.Event) {
	l.mu.Lock()
	l.ev = append(l.ev, *e)
	l.mu.Unlock()
}

func (l *eventLog) of(step string) []trace.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []trace.Event
	for _, e := range l.ev {
		if e.Step == step {
			out = append(out, e)
		}
	}
	return out
}

// The datastore falls under the floor while the copy holds its snapshot:
// the copy ends at once with that reason, nothing is tried again, and the
// snapshot is released exactly once.
func TestCopyEndsWhenTheDatastoreRunsShort(t *testing.T) {
	fastLooks(t)
	defer func(d time.Duration) { retryStep = d }(retryStep)
	retryStep = 10 * time.Millisecond
	log := &eventLog{}
	tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard, Sink: log.sink})
	trace.SetDefault(tl)
	dir := t.TempDir()
	img := randImage(t, dir, 8<<20)
	const tok = "tok-space-0123456789a"
	addr := e2eReceiver(t, filepath.Join(dir, "out.img"), 8<<20, "job1", tok)
	a := agentFlags{blockKB: 256, workers: 2, limitMbps: 8} // about 8 s for the whole image
	f := &spaceSource{img: img, free: 400 * tGiB}
	o := a.sendOptions(func(p transfer.Progress) {
		if p.TotalDone > 1<<20 {
			atomic.StoreInt64(&f.free, 40*tGiB) // the delta has eaten it: under the 50 GiB floor
		}
	})
	t0 := time.Now()
	_, err := runPassCtl(tl.With("job1", 1), f.pass(), addr, "job1", tok, false, nil, o, 20, nil, newPassCtl("job1", 1))
	low := asSpaceLow(err)
	if low == nil {
		t.Fatalf("the copy must end with the datastore as its reason: %v", err)
	}
	if low.When != spaceguard.During || low.Store.Name != "ds-prod-01" || low.Store.Free != 40*tGiB || low.Floor != 50*tGiB || low.VM != "db01" {
		t.Fatalf("reason: %+v", low)
	}
	msg := err.Error()
	if !spaceguard.IsStopped(msg) || !strings.Contains(msg, "What was copied is kept") || !strings.Contains(msg, "tried again by itself") {
		t.Fatalf("text: %s", msg)
	}
	if took := time.Since(t0); took > 5*time.Second {
		t.Fatalf("the copy went on for %s after the datastore fell under the floor", took)
	}
	if atomic.LoadInt32(&f.held) != 0 || atomic.LoadInt32(&f.cleanups) != 1 {
		t.Fatalf("the snapshot must be released once: held %d cleanups %d", f.held, f.cleanups)
	}
	// The record: one failed step with the numbers, and no retry of a
	// connection that was never the problem.
	steps := log.of("source.space")
	var failed *trace.Event
	for i := range steps {
		if steps[i].Ph == trace.PhFail {
			failed = &steps[i]
		}
	}
	if failed == nil || failed.F["store"] != "ds-prod-01" || failed.F["when"] != spaceguard.During || failed.F["free"] != 40*tGiB || failed.F["floor"] != 50*tGiB {
		t.Fatalf("the failed step with its numbers is missing: %+v", steps)
	}
	for _, e := range log.of("connect") {
		if strings.Contains(e.Msg, "retrying") {
			t.Fatalf("the copy was tried again on the same snapshot: %s", e.Msg)
		}
	}
}

// Room all the way: the copy ends well, the looks leave one line.
func TestCopyWithRoomLeavesOneLine(t *testing.T) {
	fastLooks(t)
	log := &eventLog{}
	tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard, Sink: log.sink})
	trace.SetDefault(tl)
	dir := t.TempDir()
	img := randImage(t, dir, 4<<20)
	const tok = "tok-space-0123456789b"
	addr := e2eReceiver(t, filepath.Join(dir, "out.img"), 4<<20, "job1", tok)
	a := agentFlags{blockKB: 256, workers: 2, limitMbps: 32}
	f := &spaceSource{img: img, free: 400 * tGiB}
	if _, err := runPassCtl(tl.With("job1", 1), f.pass(), addr, "job1", tok, false, nil, a.sendOptions(nil), 5, nil, newPassCtl("job1", 1)); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&f.looks) < 2 {
		t.Fatalf("the datastore was looked at %d time(s) during the copy", f.looks)
	}
	ev := log.of("source.space")
	if len(ev) != 1 || ev[0].Level != trace.Info || !strings.Contains(ev[0].Msg, "least room 350.0 GiB above the floor") || !strings.Contains(ev[0].Msg, `"ds-prod-01"`) {
		t.Fatalf("one quiet line for the pass, not one per look: %+v", ev)
	}
	if atomic.LoadInt32(&f.cleanups) != 1 {
		t.Fatalf("cleanups: %d", f.cleanups)
	}
}

// A look that cannot be made does not end a copy: said once, and the copy
// goes on to its end.
func TestALookThatFailsDoesNotEndTheCopy(t *testing.T) {
	fastLooks(t)
	log := &eventLog{}
	tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard, Sink: log.sink})
	trace.SetDefault(tl)
	dir := t.TempDir()
	img := randImage(t, dir, 4<<20)
	const tok = "tok-space-0123456789c"
	addr := e2eReceiver(t, filepath.Join(dir, "out.img"), 4<<20, "job1", tok)
	a := agentFlags{blockKB: 256, workers: 2, limitMbps: 32}
	f := &spaceSource{img: img, free: 400 * tGiB, readErr: 1}
	if _, err := runPassCtl(tl.With("job1", 1), f.pass(), addr, "job1", tok, false, nil, a.sendOptions(nil), 5, nil, newPassCtl("job1", 1)); err != nil {
		t.Fatalf("a look that fails ended the copy: %v", err)
	}
	warns := 0
	for _, e := range log.of("source.space") {
		if e.Level == trace.Warn && strings.Contains(e.Msg, "could not be read") {
			warns++
		}
	}
	if warns != 1 {
		t.Fatalf("said once that the look fails, got %d line(s): %+v", warns, log.of("source.space"))
	}
}

// Once the source is released (or about to be: a final copy whose data is
// stored) the watch ends nothing any more.
func TestWatchIsSilentOnceTheSourceIsReleased(t *testing.T) {
	tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard})
	src := &passSource{name: "db01", space: func() ([]spaceguard.Store, error) { return nil, nil }}
	w := startSpaceWatch(tl.With("job1", 1), src, true)
	low := &spaceguard.LowError{When: spaceguard.During, VM: "db01", Store: spaceguard.Store{Name: "ds", Capacity: 100 * tGiB, Free: tGiB}}
	w.low.Store(low)
	if w.err() == nil || w.tripped() != low {
		t.Fatal("a watch that found the datastore short says so while the source is held")
	}
	w.disarm()
	w.disarm() // twice is fine
	if w.err() != nil {
		t.Fatal("after the release the sender is told nothing: the adaptation must not be interrupted")
	}
	// A source without anything that grows has no watch, and every use of
	// it is a no-op.
	var none *spaceWatch = startSpaceWatch(tl.With("job1", 1), &passSource{}, false)
	if none != nil || none.err() != nil || none.tripped() != nil {
		t.Fatal("no watch for a source that holds nothing")
	}
	none.disarm()
	none.closing()
	none.progress(transfer.Progress{Phase: "syncing"})
}

// What the copy still needs, from its progress: nothing can be said in the
// first half minute.
func TestTimeLeft(t *testing.T) {
	w := &spaceWatch{}
	w.progress(transfer.Progress{Phase: "syncing", TotalDone: 10, TotalSize: 100})
	if w.timeLeft() != 0 {
		t.Fatal("too early to say")
	}
	w.first = time.Now().Add(-time.Minute)
	w.progress(transfer.Progress{Phase: "syncing", TotalDone: 25, TotalSize: 100})
	if d := w.timeLeft(); d < 170*time.Second || d > 190*time.Second {
		t.Fatalf("a quarter in one minute leaves three: %s", d)
	}
	w.progress(transfer.Progress{Phase: "finalizing", TotalDone: 100, TotalSize: 100})
	if d := w.timeLeft(); d < 170*time.Second {
		t.Fatalf("only the copy's own progress counts: %s", d)
	}
}

// Hyper-V: the volume of the VM's disks is under the floor. No checkpoint
// is asked for, and the pass ends with the volume as its reason.
func TestHypervPassRefusedOnAFullVolume(t *testing.T) {
	dir := t.TempDir()
	const id = "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a"
	disk := `D:\VMs\erp-hv\erp-hv.vhdx`
	replay := map[string]interface{}{
		"list": map[string]interface{}{"host": "HV01", "vms": []interface{}{map[string]interface{}{"id": id, "name": "erp-hv", "state": "Running", "generation": 2}}},
		"inventory": map[string]interface{}{"id": id, "name": "erp-hv", "state": "Running", "generation": 2, "cpus": 2, "memory": int64(4 << 30),
			"checkpoint_type": "Production", "disks": []interface{}{map[string]interface{}{"ct": "SCSI", "cn": 0, "cl": 0, "path": disk, "parent": "", "disknum": nil, "size": 64 << 20, "lss": 512, "exists": true}},
			"firmware": map[string]interface{}{"secure_boot": "Off", "boot": []interface{}{map[string]interface{}{"type": "Drive", "ct": "SCSI", "cn": 0, "cl": 0}}},
			"nics":     map[string]interface{}{"name": "Network Adapter", "mac": "00155D000001", "switch": "LAN"}},
	}
	rf := filepath.Join(dir, "replay.json")
	b, _ := json.Marshal(replay)
	os.WriteFile(rf, b, 0o600)
	runner, err := hyperv.ReplayRunner(rf)
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	log := &eventLog{}
	tl := trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: io.Discard, Sink: log.sink})
	trace.SetDefault(tl)
	c := hyperv.New(hyperv.Config{Runner: hyperv.RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		calls = append(calls, op)
		return runner.Run(ctx, op, script)
	}), Trace: tl, PollEvery: time.Millisecond,
		VolumeSpace: func(d string) (hyperv.Volume, error) {
			return hyperv.Volume{Root: `D:\`, Capacity: 2000 * tGiB, Free: 60 * tGiB}, nil
		}})
	src := hypervSourceWith(c, "erp-hv")
	a := agentFlags{blockKB: 1024, workers: 2}
	_, err = runPass(tl.With("job1", 1), src, "127.0.0.1:1", "job1", "tok-space-0123456789d", false, nil, a.sendOptions(nil), 2, nil)
	low := asSpaceLow(err)
	if low == nil || low.When != spaceguard.Before || low.Store.Kind != "volume" || low.Floor != 100*tGiB {
		t.Fatalf("the pass must be refused for the volume: %v", err)
	}
	if !strings.Contains(err.Error(), `volume "D:\" has 60.0 GiB free of 2.0 TiB`) || !strings.Contains(err.Error(), `No checkpoint of "erp-hv" was taken`) {
		t.Fatalf("text: %v", err)
	}
	if ops := strings.Join(calls, " "); strings.Contains(ops, "checkpoint") {
		t.Fatalf("a checkpoint was asked for: %s", ops)
	}
	failed := false
	for _, e := range log.of("source.space") {
		if e.Ph == trace.PhFail && e.F["kind"] == "volume" {
			failed = true
		}
	}
	if !failed {
		t.Fatalf("the refusal is a step of the trail: %+v", log.of("source.space"))
	}
}
